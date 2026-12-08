package store_test

import (
	"database/sql"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/identityfixture"
)

var testTenantSequence atomic.Int64

// otherTenantAdmin creates a separate organization and returns its first administrator.
func otherTenantAdmin(t *testing.T, db *sql.DB) store.Principal {
	t.Helper()
	sequence := testTenantSequence.Add(1)
	created, err := identityfixture.New(db).CreateTenant(t.Context(), identityfixture.CreateTenantInput{
		Slug: fmt.Sprintf("studio-%d", sequence), Name: "另一家工作室",
		AdminLogin: fmt.Sprintf("admin-%d@studio.example", sequence), AdminName: "另一位管理员",
	})
	must(t, err)
	return store.Principal{TenantID: created.TenantID, MemberID: created.Setup.MemberID}
}

func TestTenantProvisioningOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	input := identityfixture.CreateTenantInput{Slug: "north-studio", Name: " 北岸工作室 ", AdminLogin: " Owner@North.Example ", AdminName: "周岚"}

	for code, broken := range map[string]identityfixture.CreateTenantInput{
		"invalid_tenant_slug": {Slug: "North", Name: input.Name, AdminLogin: input.AdminLogin, AdminName: input.AdminName},
		"invalid_tenant_name": {Slug: input.Slug, Name: " ", AdminLogin: input.AdminLogin, AdminName: input.AdminName},
		"invalid_login":       {Slug: input.Slug, Name: input.Name, AdminLogin: "ab", AdminName: input.AdminName},
	} {
		_, err := identityServiceForTest(repo).CreateTenant(ctx, broken)
		requireDomainError(t, err, http.StatusBadRequest, code)
	}

	created, err := identityServiceForTest(repo).CreateTenant(ctx, input)
	must(t, err)
	admin := store.Principal{TenantID: created.TenantID, MemberID: created.Setup.MemberID, RequestID: "tenant-provisioning"}
	var userID, slug, name string
	var createdAt, updatedAt time.Time
	must(t, db.QueryRowContext(ctx, `SELECT m.user_id, t.slug, t.name, t.created_at, t.updated_at
		FROM tenant_admins a JOIN tenant_members m ON (m.tenant_id, m.id) = (a.tenant_id, a.member_id)
		JOIN tenants t ON t.id = a.tenant_id WHERE (a.tenant_id, a.member_id) = ($1, $2)`,
		admin.TenantID, admin.MemberID).Scan(&userID, &slug, &name, &createdAt, &updatedAt))
	for _, id := range []string{admin.TenantID, admin.MemberID, userID} {
		parsed, err := uuid.Parse(id)
		must(t, err)
		if parsed.Version() != 7 || parsed.String() != id {
			t.Fatalf("provisioned identity is not a canonical UUIDv7: %s", id)
		}
	}
	if slug != "north-studio" || name != "北岸工作室" || createdAt.IsZero() || !createdAt.Equal(updatedAt) ||
		created.Setup.Login != "owner@north.example" {
		t.Fatalf("unexpected provisioned tenant: %s %s %v %v %+v", slug, name, createdAt, updatedAt, created.Setup)
	}
	var operatorOrigin bool
	must(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users account
		JOIN user_account_audit_events audit ON audit.user_id = account.id
		WHERE account.id = $1 AND account.creation_source = 'operator' AND account.created_by_user_id IS NULL
		AND account.created_by_member_id IS NULL AND audit.action = 'created' AND audit.new_status = 'active'
		AND audit.actor_member_id IS NULL AND audit.actor_database_login = SESSION_USER)`, userID).Scan(&operatorOrigin))
	if !operatorOrigin {
		t.Fatal("the first administrator did not retain the provisioning operator as origin")
	}
	_, err = db.ExecContext(ctx, `UPDATE tenants SET name = name WHERE id = $1`, admin.TenantID)
	must(t, err)
	var unchanged time.Time
	must(t, db.QueryRowContext(ctx, `SELECT updated_at FROM tenants WHERE id = $1`, admin.TenantID).Scan(&unchanged))
	if !unchanged.Equal(updatedAt) {
		t.Fatal("a no-op tenant update changed updated_at")
	}
	_, err = db.ExecContext(ctx, `UPDATE tenants SET name = '北岸动画' WHERE id = $1`, admin.TenantID)
	must(t, err)
	var createdAfter, updatedAfter time.Time
	must(t, db.QueryRowContext(ctx, `SELECT created_at, updated_at FROM tenants WHERE id = $1`, admin.TenantID).Scan(&createdAfter, &updatedAfter))
	if !createdAfter.Equal(createdAt) || !updatedAfter.After(updatedAt) {
		t.Fatalf("renaming did not preserve creation and advance update timestamps: %v %v", createdAfter, updatedAfter)
	}

	// Neither the slug nor the login may be claimed twice, and a refused attempt leaves nothing behind.
	_, err = identityServiceForTest(repo).CreateTenant(ctx, identityfixture.CreateTenantInput{Slug: "north-studio", Name: "冒名", AdminLogin: "second@north.example", AdminName: "冒名者"})
	requireDomainError(t, err, http.StatusConflict, "tenant_slug_taken")
	_, err = identityServiceForTest(repo).CreateTenant(ctx, identityfixture.CreateTenantInput{Slug: "south-studio", Name: "南岸", AdminLogin: "OWNER@north.example", AdminName: "冒名者"})
	requireDomainError(t, err, http.StatusConflict, "login_taken")
	var tenants, accounts int
	must(t, db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM tenants WHERE slug IN ('north-studio', 'south-studio')),
		(SELECT count(*) FROM users WHERE name IN ('周岚', '冒名者'))`).Scan(&tenants, &accounts))
	if tenants != 1 || accounts != 1 {
		t.Fatalf("refused provisioning left %d tenants and %d accounts", tenants, accounts)
	}

	// The administrator has no password until the link is used; using it signs them in.
	const password = "a long enough passphrase"
	_, err = identityServiceForTest(repo).PasswordLogin(ctx, identityfixture.PasswordLoginInput{Login: created.Setup.Login, Password: password})
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	session, err := identityServiceForTest(repo).CompletePasswordSetup(ctx, created.Setup.Token, password)
	must(t, err)
	if session.TenantID != admin.TenantID || session.MemberID != admin.MemberID {
		t.Fatalf("the setup link opened another membership: %+v", session)
	}
	members, err := identityServiceForTest(repo).TenantMembers(ctx, identitySubjectForTest(admin))
	must(t, err)
	if len(members) != 1 || !members[0].TenantAdmin || members[0].Kind != identityfixture.MemberKindHuman || !members[0].LoginActivated {
		t.Fatalf("unexpected first administrator: %+v", members)
	}

	// The operator can let the administrator back in; the new link replaces the password and ends the old session.
	_, err = identityServiceForTest(repo).OperatorPasswordSetup(ctx, admin.TenantID, "missing")
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
	_, err = identityServiceForTest(repo).OperatorPasswordSetup(ctx, "missing", admin.MemberID)
	requireDomainError(t, err, http.StatusNotFound, "tenant_not_found")
	recovery, err := identityServiceForTest(repo).OperatorPasswordSetup(ctx, admin.TenantID, admin.MemberID)
	must(t, err)
	if recovery.Login != created.Setup.Login || recovery.Token == created.Setup.Token || !recovery.ExpiresAt.After(time.Now()) {
		t.Fatalf("unexpected recovery link: %+v", recovery)
	}
	const replacement = "another long passphrase"
	_, err = identityServiceForTest(repo).CompletePasswordSetup(ctx, recovery.Token, replacement)
	must(t, err)
	_, err = identityServiceForTest(repo).ResolveMemberSession(ctx, session.Token)
	requireStatus(t, err, http.StatusUnauthorized)
	_, err = identityServiceForTest(repo).PasswordLogin(ctx, identityfixture.PasswordLoginInput{Login: created.Setup.Login, Password: password})
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	_, err = identityServiceForTest(repo).PasswordLogin(ctx, identityfixture.PasswordLoginInput{Login: created.Setup.Login, Password: replacement})
	must(t, err)

	// A new organization starts empty and is closed to members of every other organization.
	demo := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	projects, err := definitionServiceForTest(repo).Projects(ctx, definitionActorForTest(admin))
	must(t, err)
	if len(projects) != 0 {
		t.Fatalf("a new organization already has projects: %+v", projects)
	}
	_, err = readWorkItemWorkspace(repo, ctx, admin, store.DemoProjectID)
	requireStatus(t, err, http.StatusNotFound)
	_, err = identityServiceForTest(repo).TenantMembers(ctx, identitySubjectForTest(store.Principal{TenantID: admin.TenantID, MemberID: demo.MemberID}))
	requireStatus(t, err, http.StatusForbidden)

	blank, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "从零配置"})
	must(t, err)
	workspace, err := readWorkItemWorkspace(repo, ctx, admin, blank.ID)
	must(t, err)
	views, err := newTestViewsReader(t, db, repo).Views(ctx, admin, blank.ID)
	must(t, err)
	taskTemplates, err := store.PlanningForTest(repo).TaskTemplates(ctx, admin, blank.ID)
	must(t, err)
	if len(workspace.Types)+len(workspace.Relations)+len(workspace.Records)+len(workspace.Links)+len(views)+len(taskTemplates) != 0 {
		t.Fatalf("project creation without a template populated domain data: %+v, views=%+v, taskTemplates=%+v", workspace, views, taskTemplates)
	}
	for _, preset := range []struct{ id, kind, taskTemplate string }{
		{"software", "requirement", "requirement_delivery"},
		{"content", "asset", "shot_production"},
	} {
		project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: preset.id, TemplateID: preset.id})
		must(t, err)
		workspace, err := readWorkItemWorkspace(repo, ctx, admin, project.ID)
		must(t, err)
		found := false
		for _, kind := range workspace.Types {
			found = found || kind.ID == preset.kind
		}
		packs, err := store.PlanningForTest(repo).TaskTemplates(ctx, admin, project.ID)
		must(t, err)
		if !found || len(workspace.Relations) == 0 || len(workspace.Records) != 0 || len(packs) != 1 || packs[0].ID != preset.taskTemplate {
			t.Fatalf("unexpected configuration for explicit %s template: %+v, packs=%+v", preset.id, workspace, packs)
		}
	}

	// The demo organization has logins but no passwords until the operator issues a link.
	link, err := identityServiceForTest(repo).OperatorPasswordSetup(ctx, demo.TenantID, demo.MemberID)
	must(t, err)
	if link.Login != "producer" {
		t.Fatalf("unexpected demo login: %+v", link)
	}
}

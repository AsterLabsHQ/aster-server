package definition_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestTenantProvisioningOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	input := identityfixture.CreateTenantInput{Slug: "north-studio", Name: " 北岸工作室 ", OwnerLogin: " Owner.North ", OwnerName: "周岚"}

	for code, broken := range map[string]identityfixture.CreateTenantInput{
		"invalid_tenant_slug": {Slug: "North", Name: input.Name, OwnerLogin: input.OwnerLogin, OwnerName: input.OwnerName},
		"invalid_tenant_name": {Slug: input.Slug, Name: " ", OwnerLogin: input.OwnerLogin, OwnerName: input.OwnerName},
		"invalid_login":       {Slug: input.Slug, Name: input.Name, OwnerLogin: "ab", OwnerName: input.OwnerName},
	} {
		_, err := repo.Identity.CreateTenant(ctx, broken)
		requireDomainError(t, err, http.StatusBadRequest, code)
	}

	created, err := repo.Identity.CreateTenant(ctx, input)
	must(t, err)
	admin := testworld.Actor{TenantID: created.TenantID, MemberID: created.MemberID, RequestID: "tenant-provisioning"}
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
		created.Setup.Login != "owner.north" {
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

	// Slug is platform-wide. Managed login names belong to an individual tenant.
	_, err = repo.Identity.CreateTenant(ctx, identityfixture.CreateTenantInput{Slug: "north-studio", Name: "冒名", OwnerLogin: "second-north", OwnerName: "冒名者"})
	requireDomainError(t, err, http.StatusConflict, "tenant_slug_taken")
	south, err := repo.Identity.CreateTenant(ctx, identityfixture.CreateTenantInput{Slug: "south-studio", Name: "南岸", OwnerLogin: "OWNER.NORTH", OwnerName: "冒名者"})
	must(t, err)
	if south.TenantID == admin.TenantID || south.Setup.Login != created.Setup.Login {
		t.Fatalf("managed login was not isolated by organization: %+v", south)
	}
	var tenants, accounts int
	must(t, db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM tenants WHERE slug IN ('north-studio', 'south-studio')),
		(SELECT count(*) FROM users WHERE name IN ('周岚', '冒名者'))`).Scan(&tenants, &accounts))
	if tenants != 2 || accounts != 2 {
		t.Fatalf("incorrect provisioning left %d tenants and %d accounts", tenants, accounts)
	}

	// The administrator has no password until the link is used; using it signs them in.
	const password = "a long enough passphrase"
	_, err = repo.Identity.PasswordLogin(ctx, admin.TenantID, identityfixture.PasswordLoginInput{Login: created.Setup.Login, Password: password})
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	session, err := repo.Identity.CompleteMemberPasswordSetup(ctx, admin.TenantID, created.Setup.Token, password)
	must(t, err)
	if session.TenantID != admin.TenantID || session.MemberID != admin.MemberID {
		t.Fatalf("the setup link opened another membership: %+v", session)
	}
	members, err := repo.Identity.TenantMembers(ctx, testSubject(admin))
	must(t, err)
	if len(members) != 1 || !members[0].TenantAdmin || members[0].TenantRole != "owner" || members[0].Kind != identityfixture.MemberKindHuman || !members[0].LoginActivated {
		t.Fatalf("unexpected first administrator: %+v", members)
	}

	// The operator can let the administrator back in; the new link replaces the password and ends the old session.
	_, err = repo.Identity.OperatorPasswordSetup(ctx, admin.TenantID, "missing")
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
	_, err = repo.Identity.OperatorPasswordSetup(ctx, "missing", admin.MemberID)
	requireDomainError(t, err, http.StatusNotFound, "tenant_not_found")
	recovery, err := repo.Identity.OperatorPasswordSetup(ctx, admin.TenantID, admin.MemberID)
	must(t, err)
	if recovery.Login != created.Setup.Login || recovery.Token == created.Setup.Token || !recovery.ExpiresAt.After(time.Now()) {
		t.Fatalf("unexpected recovery link: %+v", recovery)
	}
	const replacement = "another long passphrase"
	_, err = repo.Identity.CompleteMemberPasswordSetup(ctx, admin.TenantID, recovery.Token, replacement)
	must(t, err)
	_, err = repo.Identity.ResolveMemberSession(ctx, admin.TenantID, session.Token)
	requireStatus(t, err, http.StatusUnauthorized)
	_, err = repo.Identity.PasswordLogin(ctx, admin.TenantID, identityfixture.PasswordLoginInput{Login: created.Setup.Login, Password: password})
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	_, err = repo.Identity.PasswordLogin(ctx, admin.TenantID, identityfixture.PasswordLoginInput{Login: created.Setup.Login, Password: replacement})
	must(t, err)

	// A new organization starts empty and is closed to members of every other organization.
	demo := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	projects, err := repo.Definition.Projects(ctx, definitionActorForTest(admin))
	must(t, err)
	if len(projects) != 0 {
		t.Fatalf("a new organization already has projects: %+v", projects)
	}
	_, err = repo.WorkItems.Workspace(ctx, workItemActor(admin), schema.DemoProjectID)
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.Identity.TenantMembers(ctx, testSubject(testworld.Actor{TenantID: admin.TenantID, MemberID: demo.MemberID}))
	requireStatus(t, err, http.StatusForbidden)

	blank, err := createDefinitionProject(ctx, repo, admin, configmodel.CreateProjectInput{Name: "从零配置"})
	must(t, err)
	workspace, err := repo.WorkItems.Workspace(ctx, workItemActor(admin), blank.ID)
	must(t, err)
	projectRecords, err := repo.ProjectRecords(ctx, workItemActor(admin), blank.ID)
	must(t, err)
	views, err := repo.ViewsRead.Views(ctx, testSubject(admin), blank.ID)
	must(t, err)
	taskTemplates, err := repo.Planning.TaskTemplateCatalog(ctx, planningActor(admin), blank.ID)
	must(t, err)
	if len(workspace.Types)+len(workspace.Relations)+len(projectRecords)+len(views)+len(taskTemplates.Items) != 0 {
		t.Fatalf("project creation without a template populated domain data: %+v, views=%+v, taskTemplates=%+v", workspace, views, taskTemplates)
	}
	for _, preset := range []struct{ id, kind, taskTemplate string }{
		{"software", "requirement", "requirement_delivery"},
		{"content", "asset", "shot_production"},
	} {
		project, err := createDefinitionProject(ctx, repo, admin, configmodel.CreateProjectInput{Name: preset.id, TemplateID: preset.id})
		must(t, err)
		workspace, err := repo.WorkItems.Workspace(ctx, workItemActor(admin), project.ID)
		must(t, err)
		items, err := repo.ProjectRecords(ctx, workItemActor(admin), project.ID)
		must(t, err)
		found := false
		for _, kind := range workspace.Types {
			found = found || kind.ID == preset.kind
		}
		packs, err := repo.Planning.TaskTemplateCatalog(ctx, planningActor(admin), project.ID)
		must(t, err)
		if !found || len(workspace.Relations) == 0 || len(items) != 0 || len(packs.Items) != 1 || packs.Items[0].ID != preset.taskTemplate {
			t.Fatalf("unexpected configuration for explicit %s template: %+v, packs=%+v", preset.id, workspace, packs)
		}
	}

	// The demo organization has logins but no passwords until the operator issues a link.
	link, err := repo.Identity.OperatorPasswordSetup(ctx, demo.TenantID, demo.MemberID)
	must(t, err)
	if link.Login != "producer" {
		t.Fatalf("unexpected demo login: %+v", link)
	}
}

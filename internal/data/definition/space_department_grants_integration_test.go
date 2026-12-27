package definition_test

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestSpaceDepartmentGrantsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	spaces := repo.Definition
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "system-department-grants"}
	admin := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou", RequestID: "inherited-admin"}
	member := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	foreign := permissionGroupFixture(t, repo, owner)
	must(t, repo.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	must(t, repo.BootstrapTenantAdmin(ctx, foreign.TenantID, foreign.MemberID))
	definitions := []identityfixture.OrganizationDepartmentInput{
		{Key: "leadership", Name: "制作管理", Active: true, MemberIDs: []string{}},
		{Key: "leadership-west", Name: "西区制作管理", ParentKey: "leadership", Active: true, MemberIDs: []string{admin.MemberID}},
		{Key: "reviews", Name: "审核团队", Active: true, MemberIDs: []string{member.MemberID}},
		{Key: "support", Name: "其他团队", Active: true, MemberIDs: []string{}},
	}
	directory, err := repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{Departments: definitions})
	must(t, err)
	departments := make(map[string]string)
	for _, department := range directory.Departments {
		departments[department.Key] = department.ID
	}
	foreignDirectory, err := repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(foreign), foreign.RequestID, identityfixture.OrganizationDirectoryInput{Departments: definitions[:1]})
	must(t, err)

	space, err := spaces.CreateSpace(ctx, definitionActorForTest(owner), "部门系统用户组空间")
	must(t, err)
	baseline, err := spaces.SpaceDepartmentGrants(ctx, definitionActorForTest(owner), space.ID)
	must(t, err)
	if baseline.Revision != 0 || baseline.AdminDepartmentIDs == nil || baseline.MemberDepartmentIDs == nil ||
		len(baseline.AdminDepartmentIDs)+len(baseline.MemberDepartmentIDs) != 0 {
		t.Fatalf("unexpected grants for existing space: %+v", baseline)
	}
	for _, subject := range []testworld.Actor{admin, member, foreign} {
		_, err := spaces.SpaceSettings(ctx, definitionActorForTest(subject), space.ID)
		requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	}
	_, err = spaces.ReplaceSpaceDepartmentGrants(ctx, definitionActorForTest(owner), space.ID, definitionfixture.SpaceDepartmentGrantsInput{
		AdminDepartmentIDs: []string{foreignDirectory.Departments[0].ID}, MemberDepartmentIDs: []string{},
	})
	requireStatus(t, err, http.StatusBadRequest)
	input := definitionfixture.SpaceDepartmentGrantsInput{
		AdminDepartmentIDs:  []string{departments["leadership"]},
		MemberDepartmentIDs: []string{departments["leadership"], departments["reviews"]},
	}
	grants, err := spaces.ReplaceSpaceDepartmentGrants(ctx, definitionActorForTest(owner), space.ID, input)
	must(t, err)
	if grants.Revision != 1 || !slices.Equal(grants.AdminDepartmentIDs, input.AdminDepartmentIDs) || len(grants.MemberDepartmentIDs) != 2 {
		t.Fatalf("department declarations were not saved: %+v", grants)
	}
	withoutGrantedDepartment := append(slices.Clone(definitions[:2]), definitions[3])
	_, err = repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{Revision: directory.Revision, Departments: withoutGrantedDepartment})
	requireDomainError(t, err, http.StatusConflict, "organization_department_in_use")
	_, err = spaces.ReplaceSpaceDepartmentGrants(ctx, definitionActorForTest(owner), space.ID, input)
	requireStatus(t, err, http.StatusConflict)
	input.Revision = grants.Revision
	unchanged, err := spaces.ReplaceSpaceDepartmentGrants(ctx, definitionActorForTest(admin), space.ID, input)
	must(t, err)
	if unchanged.Revision != grants.Revision {
		t.Fatalf("no-op advanced grant revision: %+v", unchanged)
	}
	roleOf := func(subject testworld.Actor) string {
		t.Helper()
		spaces, err := spaces.Spaces(ctx, definitionActorForTest(subject))
		must(t, err)
		for _, item := range spaces {
			if item.ID == space.ID {
				return item.Role
			}
		}
		return ""
	}
	if roleOf(admin) != "admin" || roleOf(member) != "member" || roleOf(foreign) != "" {
		t.Fatal("department inheritance or tenant boundary did not determine effective space roles")
	}
	_, err = spaces.SpaceDepartmentGrants(ctx, definitionActorForTest(member), space.ID)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = spaces.SpaceAudit(ctx, definitionActorForTest(member), space.ID, definitionfixture.SpaceAuditQuery{})
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	userGroups, err := spaces.SpaceUserGroups(ctx, definitionActorForTest(admin), space.ID)
	must(t, err)
	if userGroups.DepartmentGrantRevision != grants.Revision || len(userGroups.SystemGroups) != 2 ||
		!slices.Contains(userGroups.SystemGroups[0].MemberIDs, admin.MemberID) || !slices.Contains(userGroups.SystemGroups[1].MemberIDs, member.MemberID) ||
		!slices.Equal(userGroups.SystemGroups[0].DepartmentIDs, input.AdminDepartmentIDs) {
		t.Fatalf("system group list did not distinguish effective people and department grants: %+v", userGroups)
	}
	memberOf := func(viewer, subject testworld.Actor) definitionfixture.SpaceMember {
		t.Helper()
		members, err := spaces.SpaceMembers(ctx, definitionActorForTest(viewer), space.ID)
		must(t, err)
		at := slices.IndexFunc(members, func(item definitionfixture.SpaceMember) bool { return item.ID == subject.MemberID })
		if at < 0 || members[at].Kind != "human" || members[at].Disabled {
			t.Fatalf("%s is missing or has a wrong kind: %+v", subject.MemberID, members)
		}
		return members[at]
	}
	leadership, reviews := departments["leadership"], departments["reviews"]
	if listed := memberOf(owner, member); listed.DirectRole != "" || !slices.Equal(listed.Departments, []definitionfixture.SpaceMemberDepartment{{ID: reviews, Name: "审核团队", Role: "member"}}) {
		t.Fatalf("the source of an inherited role is wrong: %+v", listed)
	}
	if listed := memberOf(member, admin); listed.Role != "admin" || listed.DirectRole != "" || listed.Departments != nil {
		t.Fatalf("a plain member sees the source of a role: %+v", listed)
	}
	requireDomainError(t, spaces.RemoveSpaceMember(ctx, definitionActorForTest(owner), space.ID, member.MemberID), http.StatusConflict, "space_member_inherited")
	must(t, spaces.RemoveSpaceMember(ctx, definitionActorForTest(owner), space.ID, "lin"))
	both := []definitionfixture.SpaceMemberDepartment{{ID: leadership, Name: "制作管理", Role: "admin"}}
	direct, err := spaces.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, admin.MemberID, "member")
	must(t, err)
	if listed := memberOf(owner, admin); direct.Role != "admin" || direct.DirectRole != "member" || !slices.Equal(direct.Departments, both) || !reflect.DeepEqual(listed, direct) {
		t.Fatalf("a member with both roles is %+v, and in the list %+v", direct, listed)
	}
	if roleOf(admin) != "admin" {
		t.Fatal("direct member role narrowed inherited admin role")
	}
	group, err := spaces.CreateSpaceUserGroup(ctx, definitionActorForTest(admin), space.ID, identityfixture.CreateTenantPermissionGroupInput{Name: "审核组", MemberIDs: []string{member.MemberID}})
	must(t, err)
	release := publishDefinitionTemplate(t, repo, admin, space.ID, configmodel.ProjectDefinition{Revision: 1, Types: []configmodel.ProjectWorkItemType{
		{ID: "public-ticket", Key: "public-ticket", Name: "项目普通任务"},
		{ID: "restricted-ticket", Key: "restricted-ticket", Name: "审核任务", ReadGroupIDs: []string{group.ID}},
	}})
	_, err = repo.Definition.TemplateRelease(ctx, definitionActorForTest(member), release.ID, release.Revision)
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "部门授权与项目边界", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.WorkItems.Workspace(ctx, workItemActor(member), project.ID)
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), project.ID, member.MemberID, "editor")
	must(t, err)
	ordinary, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "public-ticket", Title: "项目普通记录"}, "")
	must(t, err)
	restricted, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "restricted-ticket", Title: "空间成员组权限"}, "")
	must(t, err)
	_, err = repo.WorkItems.Record(ctx, workItemActor(member), project.ID, restricted.ID)
	must(t, err)
	view, err := repo.Views.CreatePanoramaView(ctx, viewActor(owner), viewsmodel.PanoramaViewInput{Name: "空间部门全景", SpaceID: space.ID, Visibility: "shared",
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: "public-ticket"}}})
	must(t, err)
	_, err = repo.Views.PanoramaView(ctx, viewActor(member), view.ID)
	must(t, err)

	moved := slices.Clone(definitions)
	moved[1].MemberIDs, moved[2].MemberIDs = []string{}, []string{}
	moved[3].MemberIDs = []string{admin.MemberID, member.MemberID}
	directory, err = repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{Revision: directory.Revision, Departments: moved})
	must(t, err)
	if roleOf(admin) != "member" || roleOf(member) != "" {
		t.Fatal("directory move failed to revoke inherited roles while preserving the direct member")
	}
	_, err = spaces.SpaceAudit(ctx, definitionActorForTest(admin), space.ID, definitionfixture.SpaceAuditQuery{})
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.Definition.TemplateRelease(ctx, definitionActorForTest(member), release.ID, release.Revision)
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.Views.PanoramaView(ctx, viewActor(member), view.ID)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = repo.WorkItems.Record(ctx, workItemActor(member), project.ID, restricted.ID)
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.WorkItems.Record(ctx, workItemActor(member), project.ID, ordinary.ID)
	must(t, err)
	var visible int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)
		AND customer_visible AND payload #>> '{resource,id}'=$3`, owner.TenantID, project.ID, restricted.ID).Scan(&visible))
	if visible != 0 {
		t.Fatalf("space department membership made private customer events visible: %d", visible)
	}

	directory, err = repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{Revision: directory.Revision, Departments: definitions})
	must(t, err)
	must(t, spaces.RemoveSpaceMember(ctx, definitionActorForTest(owner), space.ID, owner.MemberID))
	if roleOf(owner) != "" || roleOf(admin) != "admin" {
		t.Fatal("last direct administrator removal did not preserve the active inherited administrator")
	}
	clear := definitionfixture.SpaceDepartmentGrantsInput{Revision: grants.Revision, AdminDepartmentIDs: []string{}, MemberDepartmentIDs: []string{}}
	_, err = spaces.ReplaceSpaceDepartmentGrants(ctx, definitionActorForTest(admin), space.ID, clear)
	requireDomainError(t, err, http.StatusConflict, "last_space_admin")
	_, err = repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{Revision: directory.Revision, Departments: moved})
	requireDomainError(t, err, http.StatusConflict, "last_space_admin")
	_, err = repo.Identity.SetTenantMemberActive(ctx, testSubject(owner), owner.RequestID, admin.MemberID, false)
	requireDomainError(t, err, http.StatusConflict, "last_space_admin")
	current, err := spaces.SpaceDepartmentGrants(ctx, definitionActorForTest(admin), space.ID)
	must(t, err)
	currentDirectory, err := repo.Identity.OrganizationDirectory(ctx, testSubject(owner))
	must(t, err)
	if current.Revision != grants.Revision || currentDirectory.Revision != directory.Revision {
		t.Fatal("failed attempt to remove the last administrator advanced a revision")
	}
	_, err = spaces.SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, owner.MemberID, "admin")
	must(t, err)
	cleared, err := spaces.ReplaceSpaceDepartmentGrants(ctx, definitionActorForTest(owner), space.ID, clear)
	must(t, err)
	if cleared.Revision != grants.Revision+1 || roleOf(admin) != "member" || roleOf(member) != "" {
		t.Fatalf("clearing the grants did not preserve personal space permissions: %+v", cleared)
	}
	var audits int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM space_audit_events
		WHERE (tenant_id,space_id,event_type)=($1,$2,'space.system_department_grants_updated')`, owner.TenantID, space.ID).Scan(&audits))
	if audits != 2 {
		t.Fatalf("expected audits only for the two committed grant changes, got %d", audits)
	}
	_, err = spaces.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, member.MemberID, "member")
	must(t, err)
	_, err = repo.Identity.SetTenantMemberActive(ctx, testSubject(owner), owner.RequestID, member.MemberID, false)
	must(t, err)
	people, err := spaces.SpaceMembers(ctx, definitionActorForTest(owner), space.ID)
	must(t, err)
	userGroups, err = spaces.SpaceUserGroups(ctx, definitionActorForTest(owner), space.ID)
	must(t, err)
	if !slices.ContainsFunc(people, func(item definitionfixture.SpaceMember) bool { return item.ID == member.MemberID }) ||
		slices.Contains(userGroups.SystemGroups[1].MemberIDs, member.MemberID) || roleOf(member) != "" {
		t.Fatal("disabled direct roster entry was removed or still authorized")
	}
}

type spaceDepartmentWriteLockSpan struct{}

type spaceDepartmentWriteLockTracer struct {
	locking chan uint32
}

func (tracer spaceDepartmentWriteLockTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if ctx.Value(spaceDepartmentWriteLockSpan{}) == true && strings.Contains(query.SQL, "spaces") && strings.Contains(query.SQL, "FOR UPDATE") {
		select {
		case tracer.locking <- conn.PgConn().PID():
		default:
		}
	}
	return ctx
}

func (spaceDepartmentWriteLockTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

func TestSpaceDepartmentAdminWriteRechecksRoleAfterLockOnPostgres(t *testing.T) {
	tracer := spaceDepartmentWriteLockTracer{locking: make(chan uint32, 1)}
	db := pgfixture.OpenWithTracer(t, t.Context(), tracer)
	repo := projectfixture.New(db)
	spaces := repo.Definition
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	admin := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	must(t, repo.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	directory, err := repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{
		Departments: []identityfixture.OrganizationDepartmentInput{{Key: "leadership", Name: "管理团队", Active: true, MemberIDs: []string{admin.MemberID}}},
	})
	must(t, err)
	space, err := spaces.CreateSpace(ctx, definitionActorForTest(owner), "同一空间锁上的撤权")
	must(t, err)
	_, err = spaces.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, admin.MemberID, "member")
	must(t, err)
	_, err = spaces.ReplaceSpaceDepartmentGrants(ctx, definitionActorForTest(owner), space.ID, definitionfixture.SpaceDepartmentGrantsInput{
		AdminDepartmentIDs: []string{directory.Departments[0].ID}, MemberDepartmentIDs: []string{},
	})
	must(t, err)
	settings, err := spaces.SpaceSettings(ctx, definitionActorForTest(admin), space.ID)
	must(t, err)

	revocation, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer revocation.Rollback()
	var lockedSpace string
	must(t, revocation.QueryRowContext(ctx, `SELECT id FROM spaces WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, owner.TenantID, space.ID).Scan(&lockedSpace))
	_, err = revocation.ExecContext(ctx, `DELETE FROM space_department_grants WHERE (tenant_id,space_id,role)=($1,$2,'admin')`, owner.TenantID, space.ID)
	must(t, err)
	result := make(chan error, 1)
	go func() {
		_, err := spaces.UpdateSpaceSettings(context.WithValue(ctx, spaceDepartmentWriteLockSpan{}, true), definitionActorForTest(admin), space.ID, definitionfixture.UpdateSpaceSettingsInput{
			Name: "管理员已被撤权", BaseTimeZone: settings.BaseTimeZone, ExpectedRevision: settings.Revision,
		})
		result <- err
	}()
	var pid uint32
	select {
	case pid = <-tracer.locking:
	case err := <-result:
		t.Fatalf("settings write bypassed the space lock: %v", err)
	case <-ctx.Done():
		t.Fatal("settings write did not arrive at the space lock")
	}
	for {
		var blocked bool
		must(t, db.QueryRowContext(ctx, `SELECT cardinality(pg_blocking_pids($1)) > 0`, int32(pid)).Scan(&blocked))
		if blocked {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("settings transaction never waited for the revocation lock")
		case <-time.After(10 * time.Millisecond):
		}
	}
	must(t, revocation.Commit())
	select {
	case err := <-result:
		requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	case <-ctx.Done():
		t.Fatal("settings write did not finish after revocation")
	}
	current, err := spaces.SpaceSettings(ctx, definitionActorForTest(admin), space.ID)
	must(t, err)
	if current.Name != settings.Name || current.Revision != settings.Revision {
		t.Fatalf("stale administrator changed the space: %+v", current)
	}
}

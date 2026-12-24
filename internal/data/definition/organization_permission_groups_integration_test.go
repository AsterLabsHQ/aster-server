package definition_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemqueryfixture"
)

func TestOrganizationPermissionGroupsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "organization-groups"}
	foreign := permissionGroupFixture(t, repo, owner)
	inherited := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	explicit := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	outside := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	must(t, repo.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	must(t, repo.BootstrapTenantAdmin(ctx, foreign.TenantID, foreign.MemberID))

	empty, err := repo.Identity.OrganizationDirectory(ctx, testSubject(owner))
	must(t, err)
	if empty.Revision != 0 || empty.Departments == nil || len(empty.Departments) != 0 {
		t.Fatalf("unexpected empty directory: %+v", empty)
	}
	_, err = repo.Identity.OrganizationDirectory(ctx, testSubject(inherited))
	requireStatus(t, err, http.StatusForbidden)
	definitions := []identityfixture.OrganizationDepartmentInput{
		{Key: "review", Name: "审核部", Active: true, MemberIDs: []string{}},
		{Key: "review-west", Name: "西区审核组", ParentKey: "review", Active: true, MemberIDs: []string{"zhou", "lin"}},
		{Key: "support", Name: "交付部", Active: true, MemberIDs: []string{}},
	}
	input := identityfixture.OrganizationDirectoryInput{Revision: 0, Departments: definitions}
	directory, err := repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, input)
	must(t, err)
	if directory.Revision != 1 || len(directory.Departments) != 3 {
		t.Fatalf("directory was not published: %+v", directory)
	}
	deptID := func(directory identityfixture.OrganizationDirectory, key string) string {
		t.Helper()
		for _, department := range directory.Departments {
			if department.Key == key {
				if _, err := uuid.Parse(department.ID); err != nil {
					t.Fatalf("department has invalid system ID: %+v", department)
				}
				return department.ID
			}
		}
		t.Fatalf("unknown department in directory: %q", key)
		return ""
	}
	parentID, childID := deptID(directory, "review"), deptID(directory, "review-west")
	input.Revision = directory.Revision
	unchanged, err := repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, input)
	must(t, err)
	if unchanged.Revision != directory.Revision || deptID(unchanged, "review") != parentID {
		t.Fatalf("no-op replaced IDs or advanced revision: %+v", unchanged)
	}
	_, err = repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{Revision: 0, Departments: definitions})
	requireDomainError(t, err, http.StatusConflict, "stale_organization_directory_revision")
	cycle := slices.Clone(definitions)
	cycle[0].ParentKey = "review-west"
	_, err = repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{Revision: directory.Revision, Departments: cycle})
	requireStatus(t, err, http.StatusBadRequest)

	foreignDirectory, err := repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(foreign), foreign.RequestID, identityfixture.OrganizationDirectoryInput{
		Departments: []identityfixture.OrganizationDepartmentInput{{Key: "review", Name: "其他租户审核部", Active: true, MemberIDs: []string{}}},
	})
	must(t, err)
	foreignIDs := []string{deptID(foreignDirectory, "review")}
	if foreignIDs[0] == parentID {
		t.Fatal("stable department keys were shared across tenants")
	}

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "部门授权验收空间")
	must(t, err)
	for _, subject := range []testworld.Actor{inherited, explicit} {
		_, err := repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, subject.MemberID, "member")
		must(t, err)
	}
	options, err := repo.Definition.SearchSpacePermissionGroupDepartments(ctx, definitionActorForTest(owner), space.ID, definitionbiz.OrganizationDepartmentQuery{Name: "审核部"})
	must(t, err)
	if len(options) != 1 || options[0].ID != parentID {
		t.Fatalf("expected the exact tenant department, got %+v", options)
	}
	options, err = repo.Definition.SearchSpacePermissionGroupDepartments(ctx, definitionActorForTest(owner), space.ID, definitionbiz.OrganizationDepartmentQuery{Name: "审核"})
	must(t, err)
	if len(options) != 0 {
		t.Fatalf("partial organization name returned results: %+v", options)
	}
	options, err = repo.Definition.SearchSpacePermissionGroupDepartments(ctx, definitionActorForTest(owner), space.ID, definitionbiz.OrganizationDepartmentQuery{Name: "审核", Partial: true})
	must(t, err)
	if !slices.ContainsFunc(options, func(option definitionbiz.OrganizationDepartmentOption) bool { return option.ID == parentID }) {
		t.Fatalf("a part of the name did not find the department: %+v", options)
	}
	_, err = repo.Definition.SearchSpacePermissionGroupDepartments(ctx, definitionActorForTest(inherited), space.ID, definitionbiz.OrganizationDepartmentQuery{Name: "审核部"})
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.Definition.CreateSpaceUserGroup(ctx, definitionActorForTest(owner), space.ID, identityfixture.CreateTenantPermissionGroupInput{Name: "跨租户部门", DepartmentIDs: &foreignIDs})
	requireStatus(t, err, http.StatusBadRequest)

	parentGrant := []string{parentID}
	group, err := repo.Definition.CreateSpaceUserGroup(ctx, definitionActorForTest(owner), space.ID, identityfixture.CreateTenantPermissionGroupInput{
		Name: "审核权限", MemberIDs: []string{explicit.MemberID}, DepartmentIDs: &parentGrant,
	})
	must(t, err)
	globalGroup, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(owner), owner.RequestID, identityfixture.CreateTenantPermissionGroupInput{Name: "租户审核组", DepartmentIDs: &parentGrant})
	must(t, err)
	group, err = repo.Definition.UpdateSpaceUserGroup(ctx, definitionActorForTest(owner), space.ID, group.ID, identityfixture.UpdateTenantPermissionGroupInput{
		Name: "审核权限（已改名）", Revision: group.Revision, Active: true, MemberIDs: group.MemberIDs,
	})
	must(t, err)
	if !slices.Equal(group.DepartmentIDs, parentGrant) || !slices.Equal(group.MemberIDs, []string{explicit.MemberID}) {
		t.Fatalf("omitted departmentIds changed direct members or department grant: %+v", group)
	}
	read, err := repo.Definition.SpaceUserGroup(ctx, definitionActorForTest(owner), space.ID, group.ID)
	must(t, err)
	if len(read.Departments) != 1 || read.Departments[0].ID != parentID || read.Departments[0].Name != "审核部" || !slices.Equal(read.Departments, group.Departments) {
		t.Fatalf("the group does not name its department: %+v", read)
	}
	groupDirectory, err := repo.Definition.SpaceUserGroups(ctx, definitionActorForTest(owner), space.ID)
	must(t, err)
	var effective int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM tenant_permission_group_effective_members WHERE (tenant_id,group_id)=($1,$2)`, owner.TenantID, group.ID).Scan(&effective))
	if len(groupDirectory.CustomGroups) != 1 || groupDirectory.CustomGroups[0].MemberCount == nil || *groupDirectory.CustomGroups[0].MemberCount != effective || effective < 2 {
		t.Fatalf("the list does not count department members: %+v, want %d", groupDirectory.CustomGroups, effective)
	}
	var named int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM space_audit_events WHERE (tenant_id,space_id)=($1,$2) AND details::text LIKE '%"departments"%'`, owner.TenantID, space.ID).Scan(&named))
	if named != 0 {
		t.Fatal("names of departments reached the stored events")
	}
	_, err = repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{Revision: directory.Revision, Departments: definitions[2:]})
	requireDomainError(t, err, http.StatusConflict, "organization_department_in_use")

	groups := []string{group.ID}
	configuration := configmodel.ProjectDefinition{Revision: 1, Types: []configmodel.ProjectWorkItemType{
		{ID: "restricted", Key: "restricted", Name: "审核工作项", ReadGroupIDs: groups},
		{ID: "conditional", Key: "conditional", Name: "条件可见工作项", VisibilityRules: []configmodel.WorkItemVisibilityRule{{ID: "reviewers", Name: "审核权限组可见", Match: "always", GroupIDs: groups}}},
		{ID: "field-access", Key: "field-access", Name: "受限字段工作项", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "private", ReadGroupIDs: groups, WriteGroupIDs: groups}},
			ActionPolicy: &configmodel.WorkItemActionPolicy{Archive: &configmodel.WorkItemActionRule{GroupIDs: groups}}},
		{ID: "global-access", Key: "global-access", Name: "租户权限组工作项", ReadGroupIDs: []string{globalGroup.ID}},
	}, Fields: []configmodel.ProjectField{{ID: "private", Key: "private", Name: "审核说明", Kind: "text"}}}
	release := publishDefinitionTemplate(t, repo, owner, space.ID, configuration)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "部门继承实际权限", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	for _, subject := range []testworld.Actor{inherited, explicit} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), project.ID, subject.MemberID, "editor")
		must(t, err)
	}
	create := func(kind string, values map[string]json.RawMessage) workitemmodel.Record {
		t.Helper()
		row, err := repo.WorkItems.CreateRecord(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{Title: kind, TypeID: kind, Values: values}, "")
		must(t, err)
		return row
	}
	restricted := create("restricted", nil)
	conditional := create("conditional", nil)
	global := create("global-access", nil)
	fieldRow := create("field-access", map[string]json.RawMessage{"private": json.RawMessage(`"内部"`)})
	archiveRow := create("field-access", nil)
	assertAccess := func(actor testworld.Actor, localAllowed, globalAllowed bool) {
		t.Helper()
		page, err := repo.WorkItemQuery.QueryRecords(ctx, workItemQueryCaller(actor), project.ID, workitemqueryfixture.RecordQueryInput{})
		must(t, err)
		for _, row := range []workitemmodel.Record{restricted, conditional, global} {
			want := localAllowed
			if row.ID == global.ID {
				want = globalAllowed
			}
			present := slices.ContainsFunc(page.Items, func(item workitemqueryfixture.RecordQueryItem) bool { return item.ID == row.ID })
			_, err := repo.WorkItems.Record(ctx, workItemActor(actor), project.ID, row.ID)
			if present != want {
				t.Fatalf("work item %s listed=%t, expected %t", row.TypeID, present, want)
			}
			if want {
				must(t, err)
			} else {
				requireStatus(t, err, http.StatusNotFound)
			}
		}
		item, err := repo.WorkItems.Record(ctx, workItemActor(actor), project.ID, fieldRow.ID)
		must(t, err)
		if _, allowed := item.Values["private"]; allowed != localAllowed {
			t.Fatalf("field authorization mismatch for %s: %+v", actor.MemberID, item.Values)
		}
	}
	assertAccess(inherited, true, true)
	assertAccess(explicit, true, false)
	_, err = repo.WorkItems.Record(ctx, workItemActor(outside), project.ID, restricted.ID)
	requireStatus(t, err, http.StatusNotFound)

	values := map[string]json.RawMessage{"private": json.RawMessage(`"继承授权可以写"`)}
	fieldRow, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(inherited), project.ID, fieldRow.ID, workitemtx.UpdateRecordTxInput{Revision: fieldRow.Revision, Values: values})
	must(t, err)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(inherited), project.ID, archiveRow.ID, lifecycleFixtureRevision(t, repo, inherited, project.ID, archiveRow.ID), true)
	requireDomainError(t, err, http.StatusForbidden, "record_lifecycle_topology_authority_required")
	archived, err := repo.WorkItems.SetRecordArchived(ctx, workItemActor(owner), project.ID, archiveRow.ID, lifecycleFixtureRevision(t, repo, owner, project.ID, archiveRow.ID), true)
	must(t, err)
	if archived.ArchivedAt == nil {
		t.Fatal("administrator failed to archive the authorized work item")
	}
	archiveReplay, err := repo.WorkItems.SetRecordArchived(ctx, workItemActor(inherited), project.ID, archiveRow.ID, lifecycleFixtureRevision(t, repo, inherited, project.ID, archiveRow.ID), true)
	must(t, err)
	if archiveReplay.ArchivedAt == nil || !archiveReplay.ArchivedAt.Equal(*archived.ArchivedAt) || archiveReplay.Revision != archived.Revision {
		t.Fatal("inherited archive action changed an already archived work item")
	}

	app := issueEventTestPrincipal(t, repo, installLinkTestApplication(t, repo, owner, project, "组织权限事件隔离", "viewer",
		[]string{"work_items:read", "events:read"}), nil)
	_, err = repo.WorkItems.Record(ctx, workItemActor(app), project.ID, restricted.ID)
	requireStatus(t, err, http.StatusNotFound)
	var customerEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox
		WHERE tenant_id=$1 AND project_id=$2 AND customer_visible AND payload #>> '{resource,id}' = ANY($3::text[])`,
		owner.TenantID, project.ID, []string{restricted.ID, conditional.ID, global.ID}).Scan(&customerEvents))
	if customerEvents != 0 {
		t.Fatalf("organization-restricted records appeared in customer event projection: %d", customerEvents)
	}

	transferred := slices.Clone(definitions)
	transferred[1].ParentKey = "support"
	directory, err = repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{Revision: directory.Revision, Departments: transferred})
	must(t, err)
	if directory.Revision != 2 || deptID(directory, "review-west") != childID {
		t.Fatalf("reparenting altered child identity: %+v", directory)
	}
	assertAccess(inherited, false, false)
	assertAccess(explicit, true, false)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(inherited), project.ID, fieldRow.ID, workitemtx.UpdateRecordTxInput{Revision: fieldRow.Revision, Values: values})
	requireStatus(t, err, http.StatusForbidden)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(inherited), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, inherited, project.ID, archived.ID), true)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")

	emptyGrants := []string{}
	group, err = repo.Definition.UpdateSpaceUserGroup(ctx, definitionActorForTest(owner), space.ID, group.ID, identityfixture.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: group.MemberIDs, DepartmentIDs: &emptyGrants,
	})
	must(t, err)
	if len(group.DepartmentIDs) != 0 || !slices.Equal(group.MemberIDs, []string{explicit.MemberID}) {
		t.Fatalf("clearing departments changed the direct roster: %+v", group)
	}
	directory, err = repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{Revision: directory.Revision, Departments: definitions})
	must(t, err)
	assertAccess(inherited, false, true)
	assertAccess(explicit, true, false)
	transferredMember := slices.Clone(definitions)
	transferredMember[1].MemberIDs = []string{outside.MemberID}
	transferredMember[2].MemberIDs = []string{inherited.MemberID}
	directory, err = repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{Revision: directory.Revision, Departments: transferredMember})
	must(t, err)
	assertAccess(inherited, false, false)
	assertAccess(explicit, true, false)
	globalAfter, err := repo.Identity.TenantPermissionGroup(ctx, testSubject(owner), globalGroup.ID)
	must(t, err)
	if globalAfter.Revision != globalGroup.Revision || !slices.Equal(globalAfter.DepartmentIDs, parentGrant) {
		t.Fatalf("organization move rewrote the group binding: %+v", globalAfter)
	}
}

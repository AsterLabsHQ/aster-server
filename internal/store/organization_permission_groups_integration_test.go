package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/identityfixture"
)

func TestOrganizationPermissionGroupsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newIdentityStoreForTest(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "organization-groups"}
	foreign := permissionGroupFixture(t, db, repo, owner)
	inherited := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	explicit := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	outside := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, foreign.TenantID, foreign.MemberID))

	empty, err := identityServiceForTest(repo).OrganizationDirectory(ctx, identitySubjectForTest(owner))
	must(t, err)
	if empty.Revision != 0 || empty.Departments == nil || len(empty.Departments) != 0 {
		t.Fatalf("unexpected empty directory: %+v", empty)
	}
	_, err = identityServiceForTest(repo).OrganizationDirectory(ctx, identitySubjectForTest(inherited))
	requireStatus(t, err, http.StatusForbidden)
	definitions := []identityfixture.OrganizationDepartmentInput{
		{Key: "review", Name: "审核部", Active: true, MemberIDs: []string{}},
		{Key: "review-west", Name: "西区审核组", ParentKey: "review", Active: true, MemberIDs: []string{"zhou", "lin"}},
		{Key: "support", Name: "交付部", Active: true, MemberIDs: []string{}},
	}
	input := identityfixture.OrganizationDirectoryInput{Revision: 0, Departments: definitions}
	directory, err := identityServiceForTest(repo).ReplaceOrganizationDirectory(ctx, identitySubjectForTest(owner), owner.RequestID, input)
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
	unchanged, err := identityServiceForTest(repo).ReplaceOrganizationDirectory(ctx, identitySubjectForTest(owner), owner.RequestID, input)
	must(t, err)
	if unchanged.Revision != directory.Revision || deptID(unchanged, "review") != parentID {
		t.Fatalf("no-op replaced IDs or advanced revision: %+v", unchanged)
	}
	_, err = identityServiceForTest(repo).ReplaceOrganizationDirectory(ctx, identitySubjectForTest(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{Revision: 0, Departments: definitions})
	requireDomainError(t, err, http.StatusConflict, "stale_organization_directory_revision")
	cycle := slices.Clone(definitions)
	cycle[0].ParentKey = "review-west"
	_, err = identityServiceForTest(repo).ReplaceOrganizationDirectory(ctx, identitySubjectForTest(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{Revision: directory.Revision, Departments: cycle})
	requireStatus(t, err, http.StatusBadRequest)

	foreignDirectory, err := identityServiceForTest(repo).ReplaceOrganizationDirectory(ctx, identitySubjectForTest(foreign), foreign.RequestID, identityfixture.OrganizationDirectoryInput{
		Departments: []identityfixture.OrganizationDepartmentInput{{Key: "review", Name: "其他租户审核部", Active: true, MemberIDs: []string{}}},
	})
	must(t, err)
	foreignIDs := []string{deptID(foreignDirectory, "review")}
	if foreignIDs[0] == parentID {
		t.Fatal("stable department keys were shared across tenants")
	}

	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "部门授权验收空间")
	must(t, err)
	for _, subject := range []store.Principal{inherited, explicit} {
		_, err := definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, subject.MemberID, "member")
		must(t, err)
	}
	options, err := definitionServiceForTest(repo).SearchSpacePermissionGroupDepartments(ctx, definitionActorForTest(owner), space.ID, "审核部")
	must(t, err)
	if len(options) != 1 || options[0].ID != parentID {
		t.Fatalf("expected the exact tenant department, got %+v", options)
	}
	options, err = definitionServiceForTest(repo).SearchSpacePermissionGroupDepartments(ctx, definitionActorForTest(owner), space.ID, "审核")
	must(t, err)
	if len(options) != 0 {
		t.Fatalf("partial organization name returned results: %+v", options)
	}
	_, err = definitionServiceForTest(repo).SearchSpacePermissionGroupDepartments(ctx, definitionActorForTest(inherited), space.ID, "审核部")
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = definitionServiceForTest(repo).CreateSpaceUserGroup(ctx, definitionActorForTest(owner), space.ID, store.CreateTenantPermissionGroupInput{Name: "跨租户部门", DepartmentIDs: &foreignIDs})
	requireStatus(t, err, http.StatusBadRequest)

	parentGrant := []string{parentID}
	group, err := definitionServiceForTest(repo).CreateSpaceUserGroup(ctx, definitionActorForTest(owner), space.ID, store.CreateTenantPermissionGroupInput{
		Name: "审核权限", MemberIDs: []string{explicit.MemberID}, DepartmentIDs: &parentGrant,
	})
	must(t, err)
	globalGroup, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(owner), owner.RequestID, store.CreateTenantPermissionGroupInput{Name: "租户审核组", DepartmentIDs: &parentGrant})
	must(t, err)
	group, err = definitionServiceForTest(repo).UpdateSpaceUserGroup(ctx, definitionActorForTest(owner), space.ID, group.ID, store.UpdateTenantPermissionGroupInput{
		Name: "审核权限（已改名）", Revision: group.Revision, Active: true, MemberIDs: group.MemberIDs,
	})
	must(t, err)
	if !slices.Equal(group.DepartmentIDs, parentGrant) || !slices.Equal(group.MemberIDs, []string{explicit.MemberID}) {
		t.Fatalf("omitted departmentIds changed direct members or department grant: %+v", group)
	}
	_, err = identityServiceForTest(repo).ReplaceOrganizationDirectory(ctx, identitySubjectForTest(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{Revision: directory.Revision, Departments: definitions[2:]})
	requireDomainError(t, err, http.StatusConflict, "organization_department_in_use")

	groups := []string{group.ID}
	configuration := store.ProjectDefinition{Revision: 1, Types: []store.ProjectWorkItemType{
		{ID: "restricted", Key: "restricted", Name: "审核工作项", ReadGroupIDs: groups},
		{ID: "conditional", Key: "conditional", Name: "条件可见工作项", VisibilityRules: []store.WorkItemVisibilityRule{{ID: "reviewers", Name: "审核权限组可见", Match: "always", GroupIDs: groups}}},
		{ID: "field-access", Key: "field-access", Name: "受限字段工作项", FieldBindings: []store.ProjectFieldBinding{{FieldID: "private", ReadGroupIDs: groups, WriteGroupIDs: groups}},
			ActionPolicy: &store.WorkItemActionPolicy{Archive: &store.WorkItemActionRule{GroupIDs: groups}}},
		{ID: "global-access", Key: "global-access", Name: "租户权限组工作项", ReadGroupIDs: []string{globalGroup.ID}},
	}, Fields: []store.ProjectField{{ID: "private", Key: "private", Name: "审核说明", Kind: "text"}}}
	release := publishDefinitionFixture(t, repo, owner, space.ID, configuration)
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: "部门继承实际权限", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, subject := range []store.Principal{inherited, explicit} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, subject.MemberID, "editor")
		must(t, err)
	}
	create := func(kind string, values map[string]json.RawMessage) store.Record {
		t.Helper()
		row, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{Title: kind, TypeID: kind, Values: values}, "")
		must(t, err)
		return row
	}
	restricted := create("restricted", nil)
	conditional := create("conditional", nil)
	global := create("global-access", nil)
	fieldRow := create("field-access", map[string]json.RawMessage{"private": json.RawMessage(`"内部"`)})
	archiveRow := create("field-access", nil)
	assertAccess := func(actor store.Principal, localAllowed, globalAllowed bool) {
		t.Helper()
		page, err := queryRecords(repo, ctx, actor, project.ID, store.RecordQueryInput{})
		must(t, err)
		for _, row := range []store.Record{restricted, conditional, global} {
			want := localAllowed
			if row.ID == global.ID {
				want = globalAllowed
			}
			present := slices.ContainsFunc(page.Items, func(item store.RecordQueryItem) bool { return item.ID == row.ID })
			_, err := readWorkItemRecord(repo, ctx, actor, project.ID, row.ID)
			if present != want {
				t.Fatalf("work item %s listed=%t, expected %t", row.TypeID, present, want)
			}
			if want {
				must(t, err)
			} else {
				requireStatus(t, err, http.StatusNotFound)
			}
		}
		item, err := readWorkItemRecord(repo, ctx, actor, project.ID, fieldRow.ID)
		must(t, err)
		if _, allowed := item.Values["private"]; allowed != localAllowed {
			t.Fatalf("field authorization mismatch for %s: %+v", actor.MemberID, item.Values)
		}
	}
	assertAccess(inherited, true, true)
	assertAccess(explicit, true, false)
	_, err = readWorkItemRecord(repo, ctx, outside, project.ID, restricted.ID)
	requireStatus(t, err, http.StatusNotFound)

	values := map[string]json.RawMessage{"private": json.RawMessage(`"继承授权可以写"`)}
	fieldRow, err = updateRecordForTest(repo, ctx, inherited, project.ID, fieldRow.ID, store.UpdateRecordInput{Revision: fieldRow.Revision, Values: values})
	must(t, err)
	_, err = setWorkItemArchived(repo, ctx, inherited, project.ID, archiveRow.ID, lifecycleFixtureRevision(t, repo, inherited, project.ID, archiveRow.ID), true)
	requireDomainError(t, err, http.StatusForbidden, "record_lifecycle_topology_authority_required")
	archived, err := setWorkItemArchived(repo, ctx, owner, project.ID, archiveRow.ID, lifecycleFixtureRevision(t, repo, owner, project.ID, archiveRow.ID), true)
	must(t, err)
	if archived.ArchivedAt == nil {
		t.Fatal("administrator failed to archive the authorized work item")
	}
	archiveReplay, err := setWorkItemArchived(repo, ctx, inherited, project.ID, archiveRow.ID, lifecycleFixtureRevision(t, repo, inherited, project.ID, archiveRow.ID), true)
	must(t, err)
	if archiveReplay.ArchivedAt == nil || !archiveReplay.ArchivedAt.Equal(*archived.ArchivedAt) || archiveReplay.Revision != archived.Revision {
		t.Fatal("inherited archive action changed an already archived work item")
	}

	app := issueEventTestPrincipal(t, repo, installLinkTestApplication(t, repo, owner, project, "组织权限事件隔离", "viewer",
		[]string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeEventsRead}), nil)
	_, err = readWorkItemRecord(repo, ctx, app, project.ID, restricted.ID)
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
	directory, err = identityServiceForTest(repo).ReplaceOrganizationDirectory(ctx, identitySubjectForTest(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{Revision: directory.Revision, Departments: transferred})
	must(t, err)
	if directory.Revision != 2 || deptID(directory, "review-west") != childID {
		t.Fatalf("reparenting altered child identity: %+v", directory)
	}
	assertAccess(inherited, false, false)
	assertAccess(explicit, true, false)
	_, err = updateRecordForTest(repo, ctx, inherited, project.ID, fieldRow.ID, store.UpdateRecordInput{Revision: fieldRow.Revision, Values: values})
	requireStatus(t, err, http.StatusForbidden)
	_, err = setWorkItemArchived(repo, ctx, inherited, project.ID, archived.ID, lifecycleFixtureRevision(t, repo, inherited, project.ID, archived.ID), true)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")

	emptyGrants := []string{}
	group, err = definitionServiceForTest(repo).UpdateSpaceUserGroup(ctx, definitionActorForTest(owner), space.ID, group.ID, store.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: group.MemberIDs, DepartmentIDs: &emptyGrants,
	})
	must(t, err)
	if len(group.DepartmentIDs) != 0 || !slices.Equal(group.MemberIDs, []string{explicit.MemberID}) {
		t.Fatalf("clearing departments changed the direct roster: %+v", group)
	}
	directory, err = identityServiceForTest(repo).ReplaceOrganizationDirectory(ctx, identitySubjectForTest(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{Revision: directory.Revision, Departments: definitions})
	must(t, err)
	assertAccess(inherited, false, true)
	assertAccess(explicit, true, false)
	transferredMember := slices.Clone(definitions)
	transferredMember[1].MemberIDs = []string{outside.MemberID}
	transferredMember[2].MemberIDs = []string{inherited.MemberID}
	directory, err = identityServiceForTest(repo).ReplaceOrganizationDirectory(ctx, identitySubjectForTest(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{Revision: directory.Revision, Departments: transferredMember})
	must(t, err)
	assertAccess(inherited, false, false)
	assertAccess(explicit, true, false)
	globalAfter, err := identityServiceForTest(repo).TenantPermissionGroup(ctx, identitySubjectForTest(owner), globalGroup.ID)
	must(t, err)
	if globalAfter.Revision != globalGroup.Revision || !slices.Equal(globalAfter.DepartmentIDs, parentGrant) {
		t.Fatalf("organization move rewrote the group binding: %+v", globalAfter)
	}
}

type organizationGroupLockSpan struct{}

type organizationGroupLockTracer struct {
	contended chan struct{}
}

func (tracer organizationGroupLockTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if strings.Contains(query.SQL, "tenant_permission_group_departments") && strings.Contains(query.SQL, "NOWAIT") {
		return context.WithValue(ctx, organizationGroupLockSpan{}, true)
	}
	return ctx
}

func (tracer organizationGroupLockTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, result pgx.TraceQueryEndData) {
	var pgError *pgconn.PgError
	if ctx.Value(organizationGroupLockSpan{}) == true && errors.As(result.Err, &pgError) && pgError.Code == "55P03" {
		select {
		case tracer.contended <- struct{}{}:
		default:
		}
	}
}

func TestOrganizationDirectoryAvoidsGroupLockInversionOnPostgres(t *testing.T) {
	tracer := organizationGroupLockTracer{contended: make(chan struct{}, 1)}
	db := openProjectModelTestDBWithTracer(t, t.Context(), tracer)
	repo := newIdentityStoreForTest(db)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	input := identityfixture.OrganizationDirectoryInput{Departments: []identityfixture.OrganizationDepartmentInput{
		{Key: "review", Name: "审核", Active: true, MemberIDs: []string{"zhou"}},
	}}
	directory, err := identityServiceForTest(repo).ReplaceOrganizationDirectory(ctx, identitySubjectForTest(owner), owner.RequestID, input)
	must(t, err)
	departmentIDs := []string{directory.Departments[0].ID}
	first, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(owner), owner.RequestID, store.CreateTenantPermissionGroupInput{Name: "记录读取", DepartmentIDs: &departmentIDs})
	must(t, err)
	second, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(owner), owner.RequestID, store.CreateTenantPermissionGroupInput{Name: "操作检查", DepartmentIDs: &departmentIDs})
	must(t, err)
	groups := []string{first.ID, second.ID}
	slices.Sort(groups)

	recordWrite, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer recordWrite.Rollback()
	lock := func(id string) {
		t.Helper()
		var found string
		must(t, recordWrite.QueryRowContext(ctx, `SELECT id FROM tenant_permission_groups WHERE (tenant_id,id)=($1,$2) FOR SHARE`, owner.TenantID, id).Scan(&found))
	}
	// Record writes can hold the higher group for row visibility before the lower
	// group is checked for an action. The directory writer must release the lower
	// group if its ordered attempt cannot lock the higher group.
	lock(groups[1])
	input.Revision = directory.Revision
	input.Departments[0].MemberIDs = []string{}
	done := make(chan error, 1)
	go func() {
		_, err := identityServiceForTest(repo).ReplaceOrganizationDirectory(ctx, identitySubjectForTest(owner), owner.RequestID, input)
		done <- err
	}()
	select {
	case <-tracer.contended:
	case err := <-done:
		t.Fatalf("directory write completed before taking both group locks: %v", err)
	case <-ctx.Done():
		t.Fatal("directory write never reported the contended group lock")
	}
	lock(groups[0])
	must(t, recordWrite.Commit())
	select {
	case err := <-done:
		must(t, err)
	case <-ctx.Done():
		t.Fatal("directory write did not complete after group locks were released")
	}
	var matches int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM tenant_permission_group_effective_members
		WHERE tenant_id=$1 AND group_id=ANY($2::text[]) AND member_id='zhou'`, owner.TenantID, groups).Scan(&matches))
	if matches != 0 {
		t.Fatalf("permission membership survived directory revocation: %d groups", matches)
	}
}

package store_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"ones.local/backend/internal/store"
)

func TestProjectViewGroupAccessOnPostgres(t *testing.T) {
	ctx := t.Context()
	tracer := viewGroupWriteTracer{locking: make(chan int32, 1)}
	db := openProjectModelTestDBWithTracer(t, ctx, tracer)
	repo := newIdentityStoreForTest(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	collaborator := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	reader := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	outsider := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "共享视图用户组")
	must(t, err)
	for _, actor := range []store.Principal{collaborator, reader, outsider} {
		_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, actor.MemberID, "member")
		must(t, err)
	}
	team, err := definitionServiceForTest(repo).CreateSpaceUserGroup(ctx, definitionActorForTest(admin), space.ID, store.CreateTenantPermissionGroupInput{
		Name: "评审协作组", MemberIDs: []string{collaborator.MemberID},
	})
	must(t, err)
	tenantGroup, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "评审浏览组", MemberIDs: []string{collaborator.MemberID, reader.MemberID, "fang"},
	})
	must(t, err)
	otherSpace, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "独立的空间")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), otherSpace.ID, outsider.MemberID, "member")
	must(t, err)
	wrongScopeGroup, err := definitionServiceForTest(repo).CreateSpaceUserGroup(ctx, definitionActorForTest(admin), otherSpace.ID, store.CreateTenantPermissionGroupInput{
		Name: "异空间用户组", MemberIDs: []string{outsider.MemberID},
	})
	must(t, err)
	typeGroup, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "机密工作项类型读者", MemberIDs: []string{reader.MemberID},
	})
	must(t, err)
	definitions := rollupFixture()
	definitions.Fields = append(definitions.Fields, store.ProjectField{ID: "private-note", Key: "private-note", Name: "内部备注", Kind: "text"})
	for i := range definitions.Types {
		if definitions.Types[i].ID == "gate" {
			definitions.Types[i].FieldBindings = []store.ProjectFieldBinding{{FieldID: "private-note", ReadGroupIDs: []string{typeGroup.ID}}}
		}
	}
	definitions.Types = append(definitions.Types, store.ProjectWorkItemType{ID: "private-type", Key: "private-type", Name: "机密工作项", ReadGroupIDs: []string{typeGroup.ID}})
	release := publishDefinitionFixture(t, repo, admin, space.ID, definitions)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "项目共享视图", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, actor := range []store.Principal{collaborator, reader, outsider} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "viewer")
		must(t, err)
	}
	create := func(title string, assignees ...string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "gate", Title: title, AssigneeIDs: assignees,
			Values: map[string]json.RawMessage{"private-note": json.RawMessage(`"评审备注保密"`)},
		}, "")
		must(t, err)
		return record
	}
	first := create("团队可见", collaborator.MemberID, reader.MemberID)
	hidden := create("项目管理员可见")
	addition := create("协作者可加进视图", collaborator.MemberID)
	selected := []string{first.ID, hidden.ID}
	settings := store.ViewAccessSettings{Mode: "restricted", Grants: []store.ViewAccessGrant{{MemberID: collaborator.MemberID, Role: "viewer"}},
		GroupGrants: []store.ViewAccessGroupGrant{{GroupID: team.ID, Role: "collaborator"}, {GroupID: tenantGroup.ID, Role: "viewer"}}}
	input := store.ViewInput{Name: "限定团队评审", TypeID: "gate", Visibility: "shared", Mode: "list", Scope: "fixed", RecordIDs: &selected, Access: &settings}
	invalidInput := input
	invalidInput.Access = &store.ViewAccessSettings{Mode: "restricted", GroupGrants: []store.ViewAccessGroupGrant{{GroupID: wrongScopeGroup.ID, Role: "collaborator"}}}
	_, err = viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, invalidInput)
	requireStatus(t, err, http.StatusBadRequest)
	viewsReader := newTestViewsReader(t, db, repo)
	views, err := viewsReader.Views(ctx, admin, project.ID)
	must(t, err)
	if len(views) != 0 {
		t.Fatal("invalid group grant left a view in the project")
	}
	view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, input)
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.Modules = append(config.Modules, store.Module{ID: "team-review", TypeID: "gate", Name: "团队评审入口", DefaultViewID: view.ID})
	_, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	assertModule := func(actor store.Principal, want bool) {
		t.Helper()
		workspace, err := readWorkItemWorkspace(repo, ctx, actor, project.ID)
		must(t, err)
		if have := slices.ContainsFunc(workspace.Modules, func(m store.Module) bool { return m.DefaultViewID == view.ID || m.ID == "team-review" }); have != want {
			t.Fatalf("view module visibility for %s: got %t, want %t", actor.MemberID, have, want)
		}
	}
	assertAccess := func(actor store.Principal, canEdit bool) store.SavedView {
		t.Helper()
		assertModule(actor, true)
		item, err := viewsReader.View(ctx, actor, project.ID, view.ID)
		must(t, err)
		if item.CanEdit != canEdit || item.CanManageAccess || item.CanDelete || item.Access != nil {
			t.Fatalf("incorrect permissions for %s: %+v", actor.MemberID, item)
		}
		return item
	}
	assertHidden := func(actor store.Principal) {
		t.Helper()
		assertModule(actor, false)
		items, err := viewsReader.Views(ctx, actor, project.ID)
		must(t, err)
		if slices.ContainsFunc(items, func(item store.SavedView) bool { return item.ID == view.ID }) {
			t.Fatalf("group grant exposed a hidden view to %s", actor.MemberID)
		}
		_, err = viewsReader.View(ctx, actor, project.ID, view.ID)
		requireDomainError(t, err, http.StatusNotFound, "view_not_found")
		query := store.RecordQueryInput{ViewID: view.ID}
		_, err = queryRecords(repo, ctx, actor, project.ID, query)
		requireDomainError(t, err, http.StatusNotFound, "view_not_found")
		_, err = exportRecords(repo, ctx, actor, project.ID, recordExportInput{Query: &query})
		requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	}
	assertHidden(outsider)
	_, err = viewsReader.View(ctx, store.Principal{TenantID: admin.TenantID, MemberID: "fang"}, project.ID, view.ID)
	if err == nil {
		t.Fatal("tenant group granting a view bypassed project membership")
	}
	assertAccess(reader, false)
	current := assertAccess(collaborator, true)
	_, err = viewsServiceForTest(repo).ProjectViewAccess(ctx, viewsActorForTest(collaborator), project.ID, view.ID)
	requireStatus(t, err, http.StatusForbidden)
	updatedInput := current.ViewInput
	updatedInput.Name = "评审小组更新视图名称"
	updated, err := viewsServiceForTest(repo).UpdateView(ctx, viewsActorForTest(collaborator), project.ID, view.ID, store.ProjectViewEditInput{ViewInput: updatedInput, Revision: current.SettingsRevision})
	must(t, err)
	if updated.Name != updatedInput.Name || updated.Revision != view.Revision+1 || updated.SettingsRevision == current.SettingsRevision {
		t.Fatalf("view settings were not saved by group collaborator: %+v", updated)
	}
	operation := store.FixedViewMembershipInput{Revision: updated.MembershipRevision, AddRecordIDs: []string{addition.ID}}
	_, err = viewsServiceForTest(repo).UpdateFixedViewMembership(ctx, viewsActorForTest(reader), project.ID, view.ID, operation)
	requireStatus(t, err, http.StatusForbidden)
	_, err = viewsServiceForTest(repo).UpdateFixedViewMembership(ctx, viewsActorForTest(collaborator), project.ID, view.ID, operation)
	requireDomainError(t, err, http.StatusForbidden, "fixed_view_add_authority_required")
	adminView, err := viewsReader.View(ctx, admin, project.ID, view.ID)
	must(t, err)
	operation.Revision = adminView.MembershipRevision
	updated, err = viewsServiceForTest(repo).UpdateFixedViewMembership(ctx, viewsActorForTest(admin), project.ID, view.ID, operation)
	must(t, err)
	fields := []string{"private-note"}
	page, err := queryRecords(repo, ctx, collaborator, project.ID, store.RecordQueryInput{ViewID: view.ID, FieldIDs: &fields})
	must(t, err)
	if len(page.Items) != 2 || slices.ContainsFunc(page.Items, func(item store.RecordQueryItem) bool { return item.ID == hidden.ID }) {
		t.Fatalf("group grant changed underlying work item visibility: %+v", page.Items)
	}
	for _, item := range page.Items {
		if len(item.Values) != 0 || item.CanEdit {
			t.Fatalf("view collaboration elevated field or work item permissions: %+v", item)
		}
	}
	query := store.RecordQueryInput{ViewID: view.ID}
	export := recordExportInput{Query: &query, Columns: []string{"__title", "private-note"}}
	readerCSV, err := exportRecords(repo, ctx, reader, project.ID, export)
	must(t, err)
	if readerCSV.Count != 1 || !strings.Contains(string(readerCSV.CSV), "评审备注保密") {
		t.Fatalf("viewer export lost underlying field access: %s", readerCSV.CSV)
	}
	collaboratorCSV, err := exportRecords(repo, ctx, collaborator, project.ID, export)
	must(t, err)
	if collaboratorCSV.Count != 2 || strings.Contains(string(collaboratorCSV.CSV), "评审备注保密") {
		t.Fatalf("collaborator export elevated underlying field access: %s", collaboratorCSV.CSV)
	}
	typeView, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: "受限类型视图", TypeID: "private-type", Visibility: "shared", Mode: "list",
		Access: &store.ViewAccessSettings{Mode: "restricted", GroupGrants: settings.GroupGrants},
	})
	must(t, err)
	_, err = viewsReader.View(ctx, reader, project.ID, typeView.ID)
	must(t, err)
	_, err = viewsReader.View(ctx, collaborator, project.ID, typeView.ID)
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")

	priorClient := store.ViewAccessInput{Revision: updated.Revision, ViewAccessSettings: store.ViewAccessSettings{Mode: "restricted", Grants: []store.ViewAccessGrant{}}}
	policy, err := viewsServiceForTest(repo).UpdateProjectViewAccess(ctx, viewsActorForTest(admin), project.ID, view.ID, priorClient)
	must(t, err)
	if len(policy.GroupGrants) != 2 || len(policy.Grants) != 0 {
		t.Fatalf("omitting group grants lost existing permissions: %+v", policy)
	}
	assertAccess(collaborator, true)
	t.Run("write waits for group revocation and rechecks membership", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		revocation, err := db.BeginTx(ctx, nil)
		must(t, err)
		defer revocation.Rollback()
		// Model the locked revision and membership update in UpdateSpaceUserGroup.
		_, err = revocation.ExecContext(ctx, `UPDATE tenant_permission_groups SET revision=revision+1
			WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, team.ID)
		must(t, err)
		_, err = revocation.ExecContext(ctx, `DELETE FROM tenant_permission_group_members
			WHERE (tenant_id,group_id,member_id)=($1,$2,$3)`, admin.TenantID, team.ID, collaborator.MemberID)
		must(t, err)
		unchanged, err := viewsReader.View(ctx, collaborator, project.ID, view.ID)
		must(t, err)
		var beforeRevision int64
		must(t, db.QueryRowContext(ctx, `SELECT revision FROM project_views WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
			admin.TenantID, project.ID, view.ID).Scan(&beforeRevision))
		if !unchanged.CanEdit {
			t.Fatal("the concurrent revocation has not committed yet")
		}
		change := unchanged.ViewInput
		change.Name = "被撤权后不能写入"
		result := make(chan error, 1)
		go func() {
			_, err := viewsServiceForTest(repo).UpdateView(context.WithValue(ctx, viewGroupWriteSpan{}, true), viewsActorForTest(collaborator), project.ID, view.ID, store.ProjectViewEditInput{ViewInput: change, Revision: unchanged.SettingsRevision})
			result <- err
		}()
		var pid int32
		select {
		case pid = <-tracer.locking:
		case err := <-result:
			t.Fatalf("view update skipped the group lock: %v", err)
		case <-ctx.Done():
			t.Fatal("view update did not try to lock the group")
		}
		for {
			var blocked bool
			must(t, db.QueryRowContext(ctx, `SELECT cardinality(pg_blocking_pids($1)) > 0`, pid).Scan(&blocked))
			if blocked {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("view update did not wait for the group lock")
			case <-time.After(10 * time.Millisecond):
			}
		}
		must(t, revocation.Commit())
		select {
		case err := <-result:
			requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
		case <-ctx.Done():
			t.Fatal("view update did not finish after the concurrent revocation")
		}
		after, err := viewsReader.View(ctx, collaborator, project.ID, view.ID)
		must(t, err)
		var persistedRevision int64
		must(t, db.QueryRowContext(ctx, `SELECT revision FROM project_views WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
			admin.TenantID, project.ID, view.ID).Scan(&persistedRevision))
		if persistedRevision != beforeRevision || after.Name != unchanged.Name || after.CanEdit {
			t.Fatalf("view update survived revocation of its collaborator grant: before=%d after=%d view=%+v", beforeRevision, persistedRevision, after)
		}
	})
	team, err = definitionServiceForTest(repo).UpdateSpaceUserGroup(ctx, definitionActorForTest(admin), space.ID, team.ID, store.UpdateTenantPermissionGroupInput{
		Name: team.Name, Revision: team.Revision + 1, Active: true, MemberIDs: team.MemberIDs,
	})
	must(t, err)
	assertAccess(collaborator, true)
	_, err = definitionServiceForTest(repo).UpdateSpaceUserGroup(ctx, definitionActorForTest(admin), space.ID, team.ID, store.UpdateTenantPermissionGroupInput{
		Name: team.Name, Revision: team.Revision, Active: true, MemberIDs: []string{},
	})
	must(t, err)
	assertAccess(collaborator, false)
	_, err = identityServiceForTest(repo).UpdateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, tenantGroup.ID, store.UpdateTenantPermissionGroupInput{
		Name: tenantGroup.Name, Revision: tenantGroup.Revision, Active: false, MemberIDs: tenantGroup.MemberIDs,
	})
	must(t, err)
	assertHidden(reader)
	assertHidden(collaborator)
	policy, err = viewsServiceForTest(repo).ProjectViewAccess(ctx, viewsActorForTest(admin), project.ID, view.ID)
	must(t, err)
	if len(policy.GroupGrants) != 2 || policy.Revision != priorClient.Revision+1 {
		t.Fatalf("group lifecycle changed the view's saved policy: %+v", policy)
	}
	cleared, err := viewsServiceForTest(repo).UpdateProjectViewAccess(ctx, viewsActorForTest(admin), project.ID, view.ID, store.ViewAccessInput{
		Revision: policy.Revision, ViewAccessSettings: store.ViewAccessSettings{Mode: "restricted", Grants: []store.ViewAccessGrant{}, GroupGrants: []store.ViewAccessGroupGrant{}},
	})
	must(t, err)
	if len(cleared.GroupGrants) != 0 || cleared.Revision != policy.Revision+1 {
		t.Fatalf("explicit empty group grants did not clear the policy: %+v", cleared)
	}
}

type viewGroupWriteTracer struct{ locking chan int32 }

type viewGroupWriteSpan struct{}

func (tracer viewGroupWriteTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if ctx.Value(viewGroupWriteSpan{}) == true && strings.Contains(query.SQL, "tenant_permission_groups g") && strings.Contains(query.SQL, "FOR SHARE OF g") {
		select {
		case tracer.locking <- int32(conn.PgConn().PID()):
		default:
		}
	}
	return ctx
}

func (viewGroupWriteTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectViewGroupAccessOnPostgres(t *testing.T) {
	ctx := t.Context()
	tracer := viewGroupWriteTracer{locking: make(chan int32, 1)}
	db := pgfixture.OpenWithTracer(t, ctx, tracer)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	collaborator := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	outsider := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "共享视图用户组")
	must(t, err)
	for _, actor := range []testworld.Actor{collaborator, reader, outsider} {
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, actor.MemberID, "member")
		must(t, err)
	}
	team, err := repo.Definition.CreateSpaceUserGroup(ctx, definitionActorForAPITest(t, admin), space.ID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "评审协作组", MemberIDs: []string{collaborator.MemberID},
	})
	must(t, err)
	tenantGroup, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "评审浏览组", MemberIDs: []string{collaborator.MemberID, reader.MemberID, "fang"},
	})
	must(t, err)
	otherSpace, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "独立的空间")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), otherSpace.ID, outsider.MemberID, "member")
	must(t, err)
	wrongScopeGroup, err := repo.Definition.CreateSpaceUserGroup(ctx, definitionActorForAPITest(t, admin), otherSpace.ID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "异空间用户组", MemberIDs: []string{outsider.MemberID},
	})
	must(t, err)
	typeGroup, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "机密工作项类型读者", MemberIDs: []string{reader.MemberID},
	})
	must(t, err)
	definitions := viewFixtureRollupDefinition()
	definitions.Fields = append(definitions.Fields, configmodel.ProjectField{ID: "private-note", Key: "private-note", Name: "内部备注", Kind: "text"})
	for i := range definitions.Types {
		if definitions.Types[i].ID == "gate" {
			definitions.Types[i].FieldBindings = []configmodel.ProjectFieldBinding{{FieldID: "private-note", ReadGroupIDs: []string{typeGroup.ID}}}
		}
	}
	definitions.Types = append(definitions.Types, configmodel.ProjectWorkItemType{ID: "private-type", Key: "private-type", Name: "机密工作项", ReadGroupIDs: []string{typeGroup.ID}})
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, definitions)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "项目共享视图", SpaceID: space.ID}, release)
	must(t, err)
	for _, actor := range []testworld.Actor{collaborator, reader, outsider} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, "viewer")
		must(t, err)
	}
	create := func(title string, assignees ...string) workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "gate", Title: title, AssigneeIDs: assignees,
			Values: map[string]json.RawMessage{"private-note": json.RawMessage(`"评审备注保密"`)},
		}, "")
		must(t, err)
		return record
	}
	first := create("团队可见", collaborator.MemberID, reader.MemberID)
	hidden := create("项目管理员可见")
	addition := create("协作者可加进视图", collaborator.MemberID)
	selected := []string{first.ID, hidden.ID}
	settings := viewsmodel.ViewAccessSettings{Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{{MemberID: collaborator.MemberID, Role: "viewer"}},
		GroupGrants: []viewsmodel.ViewAccessGroupGrant{{GroupID: team.ID, Role: "collaborator"}, {GroupID: tenantGroup.ID, Role: "viewer"}}}
	input := viewsmodel.ViewInput{Name: "限定团队评审", TypeID: "gate", Visibility: "shared", Mode: "list", Scope: "fixed", RecordIDs: &selected, Access: &settings}
	invalidInput := input
	invalidInput.Access = &viewsmodel.ViewAccessSettings{Mode: "restricted", GroupGrants: []viewsmodel.ViewAccessGroupGrant{{GroupID: wrongScopeGroup.ID, Role: "collaborator"}}}
	_, err = repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, invalidInput)
	requireViewStatus(t, err, http.StatusBadRequest)
	viewsReader := newTestViewsReader(t, db, repo)
	views, err := viewsReader.Views(ctx, admin, project.ID)
	must(t, err)
	if len(views) != 0 {
		t.Fatal("invalid group grant left a view in the project")
	}
	view, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, input)
	must(t, err)
	config, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	config.Modules = append(config.Modules, configmodel.Module{ID: "team-review", TypeID: "gate", Name: "团队评审入口", DefaultViewID: view.ID})
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForAPITest(t, admin), project.ID, projectContent(config))
	must(t, err)
	assertModule := func(actor testworld.Actor, want bool) {
		t.Helper()
		workspace, err := repo.WorkItems.Workspace(ctx, workItemActorForAPITest(t, actor), project.ID)
		must(t, err)
		if have := slices.ContainsFunc(workspace.Modules, func(m configmodel.Module) bool { return m.DefaultViewID == view.ID || m.ID == "team-review" }); have != want {
			t.Fatalf("view module visibility for %s: got %t, want %t", actor.MemberID, have, want)
		}
	}
	assertAccess := func(actor testworld.Actor, canEdit bool) viewsmodel.SavedView {
		t.Helper()
		assertModule(actor, true)
		item, err := viewsReader.View(ctx, actor, project.ID, view.ID)
		must(t, err)
		if item.CanEdit != canEdit || item.CanManageAccess || item.CanDelete || item.Access != nil {
			t.Fatalf("incorrect permissions for %s: %+v", actor.MemberID, item)
		}
		return item
	}
	assertHidden := func(actor testworld.Actor) {
		t.Helper()
		assertModule(actor, false)
		items, err := viewsReader.Views(ctx, actor, project.ID)
		must(t, err)
		if slices.ContainsFunc(items, func(item viewsmodel.SavedView) bool { return item.ID == view.ID }) {
			t.Fatalf("group grant exposed a hidden view to %s", actor.MemberID)
		}
		_, err = viewsReader.View(ctx, actor, project.ID, view.ID)
		requireDomainError(t, err, http.StatusNotFound, "view_not_found")
		query := workitemquery.RecordQueryInput{ViewID: view.ID}
		_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, query)
		requireDomainError(t, err, http.StatusNotFound, "view_not_found")
		_, err = repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, workitemquery.RecordExportInput{Query: &query})
		requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	}
	assertHidden(outsider)
	_, err = viewsReader.View(ctx, testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}, project.ID, view.ID)
	if err == nil {
		t.Fatal("tenant group granting a view bypassed project membership")
	}
	assertAccess(reader, false)
	current := assertAccess(collaborator, true)
	_, err = repo.Views.ProjectViewAccess(ctx, viewFixtureActor(t, collaborator), project.ID, view.ID)
	requireViewStatus(t, err, http.StatusForbidden)
	updatedInput := current.ViewInput
	updatedInput.Name = "评审小组更新视图名称"
	updated, err := repo.Views.UpdateView(ctx, viewFixtureActor(t, collaborator), project.ID, view.ID, viewsmodel.ProjectViewEditInput{ViewInput: updatedInput, Revision: current.SettingsRevision})
	must(t, err)
	if updated.Name != updatedInput.Name || updated.Revision != view.Revision+1 || updated.SettingsRevision == current.SettingsRevision {
		t.Fatalf("view settings were not saved by group collaborator: %+v", updated)
	}
	operation := viewsmodel.FixedViewMembershipInput{Revision: updated.MembershipRevision, AddRecordIDs: []string{addition.ID}}
	_, err = repo.Views.UpdateFixedViewMembership(ctx, viewFixtureActor(t, reader), project.ID, view.ID, operation)
	requireViewStatus(t, err, http.StatusForbidden)
	_, err = repo.Views.UpdateFixedViewMembership(ctx, viewFixtureActor(t, collaborator), project.ID, view.ID, operation)
	requireDomainError(t, err, http.StatusForbidden, "fixed_view_add_authority_required")
	adminView, err := viewsReader.View(ctx, admin, project.ID, view.ID)
	must(t, err)
	operation.Revision = adminView.MembershipRevision
	updated, err = repo.Views.UpdateFixedViewMembership(ctx, viewFixtureActor(t, admin), project.ID, view.ID, operation)
	must(t, err)
	fields := []string{"private-note"}
	page, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, collaborator), project.ID, workitemquery.RecordQueryInput{ViewID: view.ID, FieldIDs: &fields})
	must(t, err)
	if len(page.Items) != 2 || slices.ContainsFunc(page.Items, func(item workitemquery.RecordQueryItem) bool { return item.ID == hidden.ID }) {
		t.Fatalf("group grant changed underlying work item visibility: %+v", page.Items)
	}
	for _, item := range page.Items {
		if len(item.Values) != 0 || item.CanEdit {
			t.Fatalf("view collaboration elevated field or work item permissions: %+v", item)
		}
	}
	query := workitemquery.RecordQueryInput{ViewID: view.ID}
	export := workitemquery.RecordExportInput{Query: &query, Columns: []string{"__title", "private-note"}}
	readerCSV, err := repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, reader), project.ID, export)
	must(t, err)
	if readerCSV.Count != 1 || !strings.Contains(string(readerCSV.CSV), "评审备注保密") {
		t.Fatalf("viewer export lost underlying field access: %s", readerCSV.CSV)
	}
	collaboratorCSV, err := repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, collaborator), project.ID, export)
	must(t, err)
	if collaboratorCSV.Count != 2 || strings.Contains(string(collaboratorCSV.CSV), "评审备注保密") {
		t.Fatalf("collaborator export elevated underlying field access: %s", collaboratorCSV.CSV)
	}
	typeView, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "受限类型视图", TypeID: "private-type", Visibility: "shared", Mode: "list",
		Access: &viewsmodel.ViewAccessSettings{Mode: "restricted", GroupGrants: settings.GroupGrants},
	})
	must(t, err)
	_, err = viewsReader.View(ctx, reader, project.ID, typeView.ID)
	must(t, err)
	_, err = viewsReader.View(ctx, collaborator, project.ID, typeView.ID)
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")

	membersOnlyChange := viewsmodel.ViewAccessInput{Revision: updated.Revision, ViewAccessSettings: viewsmodel.ViewAccessSettings{Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{}, GroupGrants: settings.GroupGrants}}
	policy, err := repo.Views.UpdateProjectViewAccess(ctx, viewFixtureActor(t, admin), project.ID, view.ID, membersOnlyChange)
	must(t, err)
	if len(policy.GroupGrants) != 2 || len(policy.Grants) != 0 {
		t.Fatalf("explicit group permissions did not round-trip: %+v", policy)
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
			_, err := repo.Views.UpdateView(context.WithValue(ctx, viewGroupWriteSpan{}, true), viewFixtureActor(t, collaborator), project.ID, view.ID, viewsmodel.ProjectViewEditInput{ViewInput: change, Revision: unchanged.SettingsRevision})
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
	team, err = repo.Definition.UpdateSpaceUserGroup(ctx, definitionActorForAPITest(t, admin), space.ID, team.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: team.Name, Revision: team.Revision + 1, Active: true, MemberIDs: team.MemberIDs,
	})
	must(t, err)
	assertAccess(collaborator, true)
	_, err = repo.Definition.UpdateSpaceUserGroup(ctx, definitionActorForAPITest(t, admin), space.ID, team.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: team.Name, Revision: team.Revision, Active: true, MemberIDs: []string{},
	})
	must(t, err)
	assertAccess(collaborator, false)
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, tenantGroup.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: tenantGroup.Name, Revision: tenantGroup.Revision, Active: false, MemberIDs: tenantGroup.MemberIDs,
	})
	must(t, err)
	assertHidden(reader)
	assertHidden(collaborator)
	policy, err = repo.Views.ProjectViewAccess(ctx, viewFixtureActor(t, admin), project.ID, view.ID)
	must(t, err)
	if len(policy.GroupGrants) != 2 || policy.Revision != membersOnlyChange.Revision+1 {
		t.Fatalf("group lifecycle changed the view's saved policy: %+v", policy)
	}
	cleared, err := repo.Views.UpdateProjectViewAccess(ctx, viewFixtureActor(t, admin), project.ID, view.ID, viewsmodel.ViewAccessInput{
		Revision: policy.Revision, ViewAccessSettings: viewsmodel.ViewAccessSettings{Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{}, GroupGrants: []viewsmodel.ViewAccessGroupGrant{}},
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

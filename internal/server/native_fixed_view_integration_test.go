package server_test

import (
	"encoding/csv"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

const unmatchedFixedViewMembershipRevision viewsmodel.ProjectViewMembershipRevision = "7777777777777777777777777777777777777777777777777777777777777777"

func TestFixedProjectViewOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "发布范围验收")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, reader.MemberID, "member")
	must(t, err)
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, viewFixtureRollupDefinition())
	projectInput := configmodel.CreateProjectInput{Name: "固定范围", SpaceID: space.ID}
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), projectInput, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, reader.MemberID, "editor")
	must(t, err)
	create := func(projectID, kind, title string, assignees ...string) workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, projectID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, AssigneeIDs: assignees}, "")
		must(t, err)
		return record
	}
	first := create(project.ID, "gate", "评审一", reader.MemberID)
	second := create(project.ID, "gate", "评审二", reader.MemberID)
	hidden := create(project.ID, "gate", "仅管理员可见")
	extra := create(project.ID, "gate", "未列入范围", reader.MemberID)
	wrongType := create(project.ID, "work", "类型不对应")
	selected := []string{first.ID, second.ID, hidden.ID}
	viewInput := viewsmodel.ViewInput{Name: "评审锁定清单", Visibility: "shared", Mode: "list", TypeID: "gate", Scope: "fixed", RecordIDs: &selected}
	view, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewInput)
	must(t, err)
	if view.Scope != "fixed" || view.Revision != 1 || view.RecordIDs != nil {
		t.Fatalf("unexpected view create response: %+v", view)
	}
	viewsReader := newTestViewsReader(t, db, repo)
	read, err := viewsReader.View(ctx, reader, project.ID, view.ID)
	must(t, err)
	views, err := viewsReader.Views(ctx, reader, project.ID)
	must(t, err)
	metadata, err := json.Marshal(views)
	must(t, err)
	if read.CanEdit || read.RecordIDs != nil || len(views) != 1 || strings.Contains(string(metadata), hidden.ID) || strings.Contains(string(metadata), "recordIds") {
		t.Fatalf("view metadata leaked the unprojected scope: %s", metadata)
	}
	oldCaller := view.ViewInput
	oldCaller.Scope = ""
	retained, err := repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, view.ID, viewsmodel.ProjectViewEditInput{ViewInput: oldCaller, Revision: view.SettingsRevision})
	must(t, err)
	if retained.Scope != "fixed" || retained.Revision != view.Revision {
		t.Fatalf("updating an existing fixed view without scope changed its behavior: %+v", retained)
	}
	oldCaller.Scope = "condition"
	_, err = repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, view.ID, viewsmodel.ProjectViewEditInput{ViewInput: oldCaller, Revision: view.SettingsRevision})
	requireDomainError(t, err, http.StatusConflict, "immutable_view_scope")
	oldCaller.Scope, oldCaller.TypeID = "fixed", "work"
	_, err = repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, view.ID, viewsmodel.ProjectViewEditInput{ViewInput: oldCaller, Revision: view.SettingsRevision})
	requireDomainError(t, err, http.StatusConflict, "immutable_fixed_view_type")
	query := workitemquery.RecordQueryInput{ViewID: view.ID, Sort: "created_asc"}
	assertQuery := func(actor testworld.Actor, request workitemquery.RecordQueryInput, want ...string) workitemquery.RecordQueryPage {
		t.Helper()
		page, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, request)
		must(t, err)
		ids := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			ids = append(ids, item.ID)
		}
		if !slices.Equal(ids, want) {
			t.Fatalf("fixed scope query = %v, want %v", ids, want)
		}
		return page
	}
	assertQuery(admin, query, first.ID, second.ID, hidden.ID)
	assertQuery(reader, query, first.ID, second.ID)
	filtered := query
	filtered.Search = "评审二"
	assertQuery(reader, filtered, second.ID)
	filtered.Search = "未列入范围"
	assertQuery(reader, filtered)
	createdLater := create(project.ID, "gate", "评审三", reader.MemberID)
	assertQuery(reader, query, first.ID, second.ID)

	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, second.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, second.ID), true)
	must(t, err)
	assertQuery(reader, query, first.ID)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, second.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, second.ID), false)
	must(t, err)
	assertQuery(reader, query, first.ID, second.ID)

	private := viewInput
	private.Visibility, private.RecordIDs = "private", &[]string{hidden.ID}
	_, err = repo.Views.CreateView(ctx, viewFixtureActor(t, reader), project.ID, private)
	requireViewStatus(t, err, http.StatusBadRequest)
	private.RecordIDs = &[]string{first.ID}
	personal, err := repo.Views.CreateView(ctx, viewFixtureActor(t, reader), project.ID, private)
	must(t, err)
	_, err = viewsReader.View(ctx, admin, project.ID, personal.ID)
	requireViewStatus(t, err, http.StatusNotFound)
	_, err = repo.Views.UpdateFixedViewMembership(ctx, viewFixtureActor(t, admin), project.ID, personal.ID, viewsmodel.FixedViewMembershipInput{Revision: unmatchedFixedViewMembershipRevision, AddRecordIDs: []string{extra.ID}})
	requireViewStatus(t, err, http.StatusNotFound)
	_, err = repo.Views.UpdateFixedViewMembership(ctx, viewFixtureActor(t, reader), project.ID, personal.ID, viewsmodel.FixedViewMembershipInput{Revision: unmatchedFixedViewMembershipRevision, RemoveRecordIDs: []string{hidden.ID}})
	requireViewStatus(t, err, http.StatusBadRequest)
	_, err = repo.Views.UpdateFixedViewMembership(ctx, viewFixtureActor(t, reader), project.ID, view.ID, viewsmodel.FixedViewMembershipInput{Revision: unmatchedFixedViewMembershipRevision, AddRecordIDs: []string{extra.ID}})
	requireViewStatus(t, err, http.StatusForbidden)
	_, err = repo.Views.UpdateFixedViewMembership(ctx, viewFixtureActor(t, admin), project.ID, view.ID, viewsmodel.FixedViewMembershipInput{Revision: unmatchedFixedViewMembershipRevision, AddRecordIDs: []string{extra.ID, wrongType.ID}})
	requireViewStatus(t, err, http.StatusBadRequest)
	sibling, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), projectInput, release)
	must(t, err)
	foreign := create(sibling.ID, "gate", "其他项目的审批入口")
	_, err = repo.Views.UpdateFixedViewMembership(ctx, viewFixtureActor(t, admin), project.ID, view.ID, viewsmodel.FixedViewMembershipInput{Revision: unmatchedFixedViewMembershipRevision, AddRecordIDs: []string{foreign.ID}})
	requireViewStatus(t, err, http.StatusBadRequest)
	assertQuery(reader, query, first.ID, second.ID)

	pageRequest := query
	pageRequest.Limit = 1
	firstPage := assertQuery(reader, pageRequest, first.ID)
	if firstPage.NextCursor == "" {
		t.Fatal("fixed view has no continuation")
	}
	change := viewsmodel.FixedViewMembershipInput{
		Revision: view.MembershipRevision, AddRecordIDs: []string{createdLater.ID}, RemoveRecordIDs: []string{first.ID},
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT test_fixed_view_event_rejected CHECK (event_type <> 'project.view_updated')`)
	must(t, err)
	if _, err := repo.Views.UpdateFixedViewMembership(ctx, viewFixtureActor(t, admin), project.ID, view.ID, change); err == nil {
		t.Fatal("fixed membership committed after its outbox event was rejected")
	}
	viewAfterFailure, err := viewsReader.View(ctx, admin, project.ID, view.ID)
	must(t, err)
	var persistedRevision int64
	must(t, db.QueryRowContext(ctx, `SELECT revision FROM project_views WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
		admin.TenantID, project.ID, view.ID).Scan(&persistedRevision))
	if persistedRevision != 1 || viewAfterFailure.SettingsRevision != view.SettingsRevision {
		t.Fatalf("view revision survived the failed transaction: rev=%d view=%+v", persistedRevision, viewAfterFailure)
	}
	assertQuery(reader, query, first.ID, second.ID)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT test_fixed_view_event_rejected`)
	must(t, err)
	updated, err := repo.Views.UpdateFixedViewMembership(ctx, viewFixtureActor(t, admin), project.ID, view.ID, change)
	must(t, err)
	if updated.Revision != 2 || updated.RecordIDs != nil {
		t.Fatalf("unexpected change result: %+v", updated)
	}
	pageRequest.Cursor = firstPage.NextCursor
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, reader), project.ID, pageRequest)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	assertQuery(reader, query, second.ID, createdLater.ID)
	noOp, err := repo.Views.UpdateFixedViewMembership(ctx, viewFixtureActor(t, admin), project.ID, view.ID, viewsmodel.FixedViewMembershipInput{
		Revision: updated.MembershipRevision, AddRecordIDs: []string{createdLater.ID}, RemoveRecordIDs: []string{extra.ID},
	})
	must(t, err)
	if noOp.Revision != 2 {
		t.Fatalf("repeated membership change advanced view revision: %+v", noOp)
	}
	exported, err := repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, reader), project.ID, workitemquery.RecordExportInput{Query: &query, Columns: []string{"__id"}})
	must(t, err)
	rows, err := csv.NewReader(strings.NewReader(string(exported.CSV))).ReadAll()
	must(t, err)
	if !reflect.DeepEqual(rows, [][]string{{"工作项 ID"}, {second.ID}, {createdLater.ID}}) {
		t.Fatalf("CSV escaped fixed scope or current permissions: %v", rows)
	}
	var emitted int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id=$2
		AND event_type='project.view_updated' AND payload->'resource'->>'id'=$3
		AND (payload->'data') = jsonb_build_object('viewId',$3::text)`, admin.TenantID, project.ID, view.ID).Scan(&emitted))
	if emitted != 1 {
		t.Fatalf("expected one metadata-only view update event, found %d", emitted)
	}
	must(t, repo.Views.DeleteView(ctx, viewFixtureActor(t, admin), project.ID, view.ID, updated.LifecycleRevision))
	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, reader), project.ID, createdLater.ID)
	must(t, err)
	var remaining int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM project_view_records WHERE (tenant_id,project_id,view_id)=($1,$2,$3)`,
		admin.TenantID, project.ID, view.ID).Scan(&remaining))
	if remaining != 3 {
		t.Fatalf("expected 3 retained scope links, found %d", remaining)
	}
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, reader), project.ID, query)
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	_, err = repo.Views.RestoreViewFromRecycleBin(ctx, viewFixtureActor(t, admin), project.ID, view.ID, projectViewTombstoneRevisionFixture(t, repo, admin, project.ID, view.ID))
	must(t, err)
	assertQuery(reader, query, second.ID, createdLater.ID)
}

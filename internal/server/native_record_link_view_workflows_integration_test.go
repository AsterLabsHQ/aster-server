package server_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestOrdinaryRelatedViewSourceWorkflowsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "关联来源工作流范围")
	must(t, err)
	const formID, viewID, sourceID, relationID = "request-detail", "issues", "primary", "followup"
	const ordinary, urgent, urgentViewID = "standard-flow", "urgent-flow", "urgent-issues"
	workflow := func(id, name string) configmodel.ProjectWorkflow {
		return configmodel.ProjectWorkflow{ID: id, Key: id, Name: name, InitialStatusID: "todo",
			Statuses: []configmodel.WorkflowStatus{{ID: "todo", Name: "待处理", Category: "todo"}}}
	}
	filter := viewsmodel.RecordQueryFilter{FieldID: "review", Operator: "eq", Value: json.RawMessage(`"include"`)}
	configuration := configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", DetailFormID: formID},
			{ID: "issue", Key: "issue", Name: "缺陷", WorkflowIDs: []string{ordinary, urgent}, DefaultWorkflowID: ordinary,
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "review"}, {FieldID: "rush"}},
				WorkflowSelectionRules: []configmodel.WorkflowSelectionRule{{ID: "rush", WorkflowID: urgent,
					Conditions: []configmodel.ProjectFormCondition{{FieldID: "rush", Equals: json.RawMessage("true")}}}},
			},
		},
		Fields: []configmodel.ProjectField{
			{ID: "review", Key: "review", Name: "评审", Kind: "text"},
			{ID: "rush", Key: "rush", Name: "加急", Kind: "boolean"},
		},
		Workflows: []configmodel.ProjectWorkflow{workflow(ordinary, "常规流程"), workflow(urgent, "加急流程")},
		Relations: []configmodel.Relation{{ID: relationID, Name: "关联缺陷", ReverseName: "来源需求", SourceTypeID: "request", TargetTypeID: "issue"}},
		Forms: []configmodel.ProjectForm{{ID: formID, Key: formID, Name: "需求详情", Context: "detail", TypeID: "request",
			DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "related", Name: "关联", RelatedViews: []configmodel.ProjectDetailRelatedView{{
				ID: viewID, Name: "常规缺陷", Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}},
				Sources: []configmodel.ProjectDetailRelatedViewSource{{ID: sourceID, Name: "常规流程", RelationID: relationID, Direction: "outbound",
					WorkflowIDs: []string{ordinary}, Filter: &filter}},
			}}}}},
		}},
	}
	tab := &configuration.Forms[0].DetailLayout.Tabs[0]
	urgentView := tab.RelatedViews[0]
	urgentView.ID, urgentView.Name = urgentViewID, "加急缺陷"
	urgentView.Sources = slices.Clone(urgentView.Sources)
	urgentView.Sources[0].Name, urgentView.Sources[0].WorkflowIDs = "加急流程", []string{urgent}
	tab.RelatedViews = append(tab.RelatedViews, urgentView)
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, configuration)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "按流程筛选关联的项目", SpaceID: space.ID}, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	anchor, err := createAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "request", Title: "需求"}, "")
	must(t, err)
	issue := func(title, workflowID, review string) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: title, WorkflowID: workflowID,
			Values: map[string]json.RawMessage{"review": json.RawMessage(`"` + review + `"`)}}, "")
		must(t, err)
		return item
	}
	priorLocal := issue("已关联 常规", ordinary, "include")
	priorUrgent := issue("已关联 加急", urgent, "include")
	for _, item := range []workitemmodel.Record{priorLocal, priorUrgent} {
		_, err := repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, editor), project.ID, workitemmodel.CreateLinkInput{RelationID: relationID, SourceID: anchor.ID, TargetID: item.ID})
		must(t, err)
	}
	local := issue("候选 常规", ordinary, "include")
	remoteWorkflow := issue("候选 加急", urgent, "include")
	adjustable := issue("候选 可调整", ordinary, "exclude")
	issue("候选 不得改流程", urgent, "exclude")
	guard := workitemfixture.RecordLinkViewAttachGuard{ViewID: viewID, SourceID: sourceID, ExpectedConfigRevision: 1,
		ExpectedFormID: formID, ExpectedAnchorRevision: currentWorkItemRevision(t, repo, editor, project.ID, anchor.ID)}
	options, err := repo.WorkItems.LocalRelatedViewCreateOptions(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, viewID, sourceID)
	must(t, err)
	expectedLink := workitemmodel.CreateRecordInitialLink{RelationID: relationID, Direction: "reverse", RecordID: anchor.ID,
		ViewID: viewID, SourceID: sourceID, ExpectedFormID: formID, ExpectedAnchorRevision: guard.ExpectedAnchorRevision}
	if options.TypeID != "issue" || options.InitialLink != expectedLink || options.ExpectedConfigRevision != guard.ExpectedConfigRevision || options.DefaultWorkflowID != ordinary ||
		!slices.Equal(options.Workflows, []workitemmodel.RecordFormWorkflow{{ID: ordinary, Name: "常规流程"}}) {
		t.Fatalf("source-scoped create options disclosed extra workflows or omitted the permitted default: %+v", options)
	}
	options, err = repo.WorkItems.LocalRelatedViewCreateOptions(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, urgentViewID, sourceID)
	must(t, err)
	if options.InitialLink.ViewID != urgentViewID || options.DefaultWorkflowID != "" ||
		!slices.Equal(options.Workflows, []workitemmodel.RecordFormWorkflow{{ID: urgent, Name: "加急流程"}}) {
		t.Fatalf("create options advertised an out-of-scope default: %+v", options)
	}
	_, err = repo.WorkItems.LocalRelatedViewCreateOptions(ctx, workItemActorForAPITest(t, viewer), project.ID, anchor.ID, viewID, sourceID)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	detail, err := repo.WorkItems.RecordDetailForm(ctx, workItemActorForAPITest(t, viewer), project.ID, anchor.ID)
	must(t, err)
	if detail.DetailLayout == nil || len(detail.DetailLayout.Tabs[0].RelatedViews) != 2 {
		t.Fatalf("viewer lost the permitted detail views: %+v", detail.DetailLayout)
	}
	runtime, err := json.Marshal(detail.DetailLayout)
	must(t, err)
	if bytes.Contains(runtime, []byte(`"workflowIds"`)) {
		t.Fatalf("unscoped detail disclosed authoring workflow IDs: %s", runtime)
	}
	assertSingleRead := func(items []workitemfixture.RecordRelatedViewItem) {
		t.Helper()
		if len(items) != 1 || items[0].RecordID != priorLocal.ID {
			t.Fatalf("combined view included a record outside the source workflow: %+v", items)
		}
	}
	scoped, err := repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: viewID, SourceID: sourceID})
	must(t, err)
	if len(scoped.Items) != 1 || scoped.Items[0].Record.ID != priorLocal.ID {
		t.Fatalf("source-scoped links ignored the workflow: %+v", scoped)
	}
	merged, err := repo.WorkItems.ReadRecordRelatedView(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, viewID, workitemmodel.RecordPageQuery{})
	must(t, err)
	assertSingleRead(merged.Items)
	queried, err := repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, viewID, workitemfixture.RecordRelatedViewQuery{SortColumnID: "title"})
	must(t, err)
	assertSingleRead(queried.Items)
	unscoped, err := repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{RelationID: relationID, Direction: "outbound"})
	must(t, err)
	if len(unscoped.Items) != 2 {
		t.Fatalf("source workflow changed unscoped relationship behavior: %+v", unscoped)
	}

	query := workitemfixture.RecordLinkCandidateQuery{ViewID: viewID, SourceID: sourceID, Search: "候选"}
	page, err := repo.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, query)
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != local.ID || page.Items[0].RequiresAdjustment {
		t.Fatalf("ordinary candidate search ignored the workflow: %+v", page)
	}
	query.Adjustable = true
	page, err = repo.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, query)
	must(t, err)
	if len(page.Items) != 2 || page.Items[0].ID != adjustable.ID || !page.Items[0].RequiresAdjustment ||
		page.Items[1].ID != local.ID || page.Items[1].RequiresAdjustment {
		t.Fatalf("adjustable search treated the workflow as an editable field: %+v", page)
	}

	counts := func() [4]int {
		t.Helper()
		var cells [4]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM records WHERE (tenant_id,project_id)=($1,$2)),
			(SELECT count(*) FROM record_links WHERE (tenant_id,project_id)=($1,$2)),
			(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)),
			(SELECT count(*) FROM idempotency_keys WHERE (tenant_id,project_id)=($1,$2))`, admin.TenantID, project.ID).
			Scan(&cells[0], &cells[1], &cells[2], &cells[3]))
		return cells
	}
	before := counts()
	_, err = repo.WorkItems.BatchCreateRecordLinksFromView(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, guard, []string{local.ID, remoteWorkflow.ID})
	requireDomainError(t, err, http.StatusConflict, "record_link_view_workflow_mismatch")
	_, err = repo.WorkItems.PreviewLocalRelatedViewAttach(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, guard, []string{adjustable.ID, remoteWorkflow.ID})
	requireDomainError(t, err, http.StatusConflict, "record_link_view_workflow_mismatch")
	create := workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "工作流必须在来源范围内", WorkflowID: urgent,
		ExpectedConfigRevision: &guard.ExpectedConfigRevision,
		Values:                 map[string]json.RawMessage{"review": json.RawMessage(`"include"`), "rush": json.RawMessage(`true`)},
		InitialLinks: []workitemmodel.CreateRecordInitialLink{{RecordID: anchor.ID, ViewID: viewID, SourceID: sourceID, RelationID: relationID,
			Direction: "reverse", ExpectedFormID: formID, ExpectedAnchorRevision: guard.ExpectedAnchorRevision}},
	}
	const retry = "guarded-view-create"
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, create, retry)
	requireDomainError(t, err, http.StatusConflict, "record_link_view_workflow_mismatch")
	create.WorkflowID = ""
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, create, retry)
	requireDomainError(t, err, http.StatusConflict, "record_link_view_workflow_mismatch")
	if after := counts(); after != before {
		t.Fatalf("rejected workflow writes committed a record, link, event or receipt: %v -> %v", before, after)
	}
	plan, err := repo.WorkItems.PreviewLocalRelatedViewAttach(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, guard, []string{adjustable.ID})
	must(t, err)
	links, err := repo.WorkItems.ConfirmLocalRelatedViewAttach(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, guard, []string{adjustable.ID}, plan.PreviewHash)
	must(t, err)
	if !slices.Equal(links, []workitemmodel.Link{{RelationID: relationID, SourceID: anchor.ID, TargetID: adjustable.ID}}) {
		t.Fatalf("matching workflow did not support adjustment and attach: %+v", links)
	}
	delete(create.Values, "rush")
	created, err := createAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, create, retry)
	must(t, err)
	if created.WorkflowID != ordinary {
		t.Fatalf("guarded creation did not accept the eligible default workflow: %+v", created)
	}
}

package store_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestOrdinaryRelatedViewSourceWorkflowsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "关联来源工作流范围")
	must(t, err)
	const formID, viewID, sourceID, relationID = "request-detail", "issues", "primary", "followup"
	const ordinary, urgent, urgentViewID = "standard-flow", "urgent-flow", "urgent-issues"
	workflow := func(id, name string) store.ProjectWorkflow {
		return store.ProjectWorkflow{ID: id, Key: id, Name: name, InitialStatusID: "todo",
			Statuses: []store.WorkflowStatus{{ID: "todo", Name: "待处理", Category: "todo"}}}
	}
	filter := store.RecordQueryFilter{FieldID: "review", Operator: "eq", Value: json.RawMessage(`"include"`)}
	configuration := store.ProjectDefinition{Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", DetailFormID: formID},
			{ID: "issue", Key: "issue", Name: "缺陷", WorkflowIDs: []string{ordinary, urgent}, DefaultWorkflowID: ordinary,
				FieldBindings: []store.ProjectFieldBinding{{FieldID: "review"}, {FieldID: "rush"}},
				WorkflowSelectionRules: []store.WorkflowSelectionRule{{ID: "rush", WorkflowID: urgent,
					Conditions: []store.ProjectFormCondition{{FieldID: "rush", Equals: json.RawMessage("true")}}}},
			},
		},
		Fields: []store.ProjectField{
			{ID: "review", Key: "review", Name: "评审", Kind: "text"},
			{ID: "rush", Key: "rush", Name: "加急", Kind: "boolean"},
		},
		Workflows: []store.ProjectWorkflow{workflow(ordinary, "常规流程"), workflow(urgent, "加急流程")},
		Relations: []store.Relation{{ID: relationID, Name: "关联缺陷", ReverseName: "来源需求", SourceTypeID: "request", TargetTypeID: "issue"}},
		Forms: []store.ProjectForm{{ID: formID, Key: formID, Name: "需求详情", Context: "detail", TypeID: "request",
			DetailLayout: &store.ProjectDetailLayout{Tabs: []store.ProjectDetailLayoutTab{{ID: "related", Name: "关联", RelatedViews: []store.ProjectDetailRelatedView{{
				ID: viewID, Name: "常规缺陷", Columns: []store.ProjectRelatedViewColumn{{Kind: "title"}},
				Sources: []store.ProjectDetailRelatedViewSource{{ID: sourceID, Name: "常规流程", RelationID: relationID, Direction: "outbound",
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
	release := publishDefinitionFixture(t, repo, admin, space.ID, configuration)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "按流程筛选关联的项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	anchor, err := createRecordForTest(repo, ctx, editor, project.ID, store.CreateRecordInput{TypeID: "request", Title: "需求"}, "")
	must(t, err)
	issue := func(title, workflowID, review string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, editor, project.ID, store.CreateRecordInput{TypeID: "issue", Title: title, WorkflowID: workflowID,
			Values: map[string]json.RawMessage{"review": json.RawMessage(`"` + review + `"`)}}, "")
		must(t, err)
		return item
	}
	priorLocal := issue("已关联 常规", ordinary, "include")
	priorUrgent := issue("已关联 加急", urgent, "include")
	for _, item := range []store.Record{priorLocal, priorUrgent} {
		_, err := workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(editor), project.ID, store.CreateLinkInput{RelationID: relationID, SourceID: anchor.ID, TargetID: item.ID})
		must(t, err)
	}
	local := issue("候选 常规", ordinary, "include")
	remoteWorkflow := issue("候选 加急", urgent, "include")
	adjustable := issue("候选 可调整", ordinary, "exclude")
	issue("候选 不得改流程", urgent, "exclude")
	guard := workitemfixture.RecordLinkViewAttachGuard{ViewID: viewID, SourceID: sourceID, ExpectedConfigRevision: 1,
		ExpectedFormID: formID, ExpectedAnchorRevision: readRelatedViewAnchorRevision(t, repo, editor, project.ID, anchor.ID)}
	options, err := workItemServiceForTest(repo).LocalRelatedViewCreateOptions(ctx, workItemActorForTest(editor), project.ID, anchor.ID, viewID, sourceID)
	must(t, err)
	expectedLink := store.CreateRecordInitialLink{RelationID: relationID, Direction: "reverse", RecordID: anchor.ID,
		ViewID: viewID, SourceID: sourceID, ExpectedFormID: formID, ExpectedAnchorRevision: guard.ExpectedAnchorRevision}
	if options.TypeID != "issue" || options.InitialLink != expectedLink || options.ExpectedConfigRevision != guard.ExpectedConfigRevision || options.DefaultWorkflowID != ordinary ||
		!slices.Equal(options.Workflows, []store.RecordFormWorkflow{{ID: ordinary, Name: "常规流程"}}) {
		t.Fatalf("source-scoped create options disclosed extra workflows or omitted the permitted default: %+v", options)
	}
	options, err = workItemServiceForTest(repo).LocalRelatedViewCreateOptions(ctx, workItemActorForTest(editor), project.ID, anchor.ID, urgentViewID, sourceID)
	must(t, err)
	if options.InitialLink.ViewID != urgentViewID || options.DefaultWorkflowID != "" ||
		!slices.Equal(options.Workflows, []store.RecordFormWorkflow{{ID: urgent, Name: "加急流程"}}) {
		t.Fatalf("create options advertised an out-of-scope default: %+v", options)
	}
	_, err = workItemServiceForTest(repo).LocalRelatedViewCreateOptions(ctx, workItemActorForTest(viewer), project.ID, anchor.ID, viewID, sourceID)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	detail, err := readWorkItemRecordDetailForm(repo, ctx, viewer, project.ID, anchor.ID)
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
	scoped, err := workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(editor), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: viewID, SourceID: sourceID})
	must(t, err)
	if len(scoped.Items) != 1 || scoped.Items[0].Record.ID != priorLocal.ID {
		t.Fatalf("source-scoped links ignored the workflow: %+v", scoped)
	}
	merged, err := workItemServiceForTest(repo).ReadRecordRelatedView(ctx, workItemActorForTest(editor), project.ID, anchor.ID, viewID, store.RecordPageQuery{})
	must(t, err)
	assertSingleRead(merged.Items)
	queried, err := workItemServiceForTest(repo).QueryRecordRelatedView(ctx, workItemActorForTest(editor), project.ID, anchor.ID, viewID, workitemfixture.RecordRelatedViewQuery{SortColumnID: "title"})
	must(t, err)
	assertSingleRead(queried.Items)
	unscoped, err := workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(editor), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{RelationID: relationID, Direction: "outbound"})
	must(t, err)
	if len(unscoped.Items) != 2 {
		t.Fatalf("source workflow changed unscoped relationship behavior: %+v", unscoped)
	}

	query := workitemfixture.RecordLinkCandidateQuery{ViewID: viewID, SourceID: sourceID, Search: "候选"}
	page, err := workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(editor), project.ID, anchor.ID, query)
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != local.ID || page.Items[0].RequiresAdjustment {
		t.Fatalf("ordinary candidate search ignored the workflow: %+v", page)
	}
	query.Adjustable = true
	page, err = workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(editor), project.ID, anchor.ID, query)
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
	_, err = workItemServiceForTest(repo).BatchCreateRecordLinksFromView(ctx, workItemActorForTest(editor), project.ID, anchor.ID, guard, []string{local.ID, remoteWorkflow.ID})
	requireDomainError(t, err, http.StatusConflict, "record_link_view_workflow_mismatch")
	_, err = workItemServiceForTest(repo).PreviewLocalRelatedViewAttach(ctx, workItemActorForTest(editor), project.ID, anchor.ID, guard, []string{adjustable.ID, remoteWorkflow.ID})
	requireDomainError(t, err, http.StatusConflict, "record_link_view_workflow_mismatch")
	create := store.CreateRecordInput{TypeID: "issue", Title: "工作流必须在来源范围内", WorkflowID: urgent,
		ExpectedConfigRevision: &guard.ExpectedConfigRevision,
		Values:                 map[string]json.RawMessage{"review": json.RawMessage(`"include"`), "rush": json.RawMessage(`true`)},
		InitialLinks: []store.CreateRecordInitialLink{{RecordID: anchor.ID, ViewID: viewID, SourceID: sourceID, RelationID: relationID,
			Direction: "reverse", ExpectedFormID: formID, ExpectedAnchorRevision: guard.ExpectedAnchorRevision}},
	}
	const retry = "guarded-view-create"
	_, err = createRecordForTest(repo, ctx, editor, project.ID, create, retry)
	requireDomainError(t, err, http.StatusConflict, "record_link_view_workflow_mismatch")
	create.WorkflowID = ""
	_, err = createRecordForTest(repo, ctx, editor, project.ID, create, retry)
	requireDomainError(t, err, http.StatusConflict, "record_link_view_workflow_mismatch")
	if after := counts(); after != before {
		t.Fatalf("rejected workflow writes committed a record, link, event or receipt: %v -> %v", before, after)
	}
	plan, err := workItemServiceForTest(repo).PreviewLocalRelatedViewAttach(ctx, workItemActorForTest(editor), project.ID, anchor.ID, guard, []string{adjustable.ID})
	must(t, err)
	links, err := workItemServiceForTest(repo).ConfirmLocalRelatedViewAttach(ctx, workItemActorForTest(editor), project.ID, anchor.ID, guard, []string{adjustable.ID}, plan.PreviewHash)
	must(t, err)
	if !slices.Equal(links, []store.Link{{RelationID: relationID, SourceID: anchor.ID, TargetID: adjustable.ID}}) {
		t.Fatalf("matching workflow did not support adjustment and attach: %+v", links)
	}
	delete(create.Values, "rush")
	created, err := createRecordForTest(repo, ctx, editor, project.ID, create, retry)
	must(t, err)
	if created.WorkflowID != ordinary {
		t.Fatalf("guarded creation did not accept the eligible default workflow: %+v", created)
	}
}

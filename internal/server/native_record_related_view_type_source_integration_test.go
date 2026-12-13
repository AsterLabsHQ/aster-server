package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestRecordRelatedViewTypeSourceOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	const kind, formID, viewID, relationID = "issue", "issue-detail", "issue-view", "related-issues"
	const related, direct, restricted = "related", "direct", "restricted"
	const ordinary, urgent, reviewer = "ordinary", "urgent", "reviewer"
	workflow := func(id, name string) configmodel.ProjectWorkflow {
		return configmodel.ProjectWorkflow{ID: id, Key: id, Name: name, InitialStatusID: "todo",
			Statuses: []configmodel.WorkflowStatus{{ID: "todo", Name: "待处理", Category: "todo"}}}
	}
	view := configmodel.ProjectDetailRelatedView{ID: viewID, Name: "缺陷汇总", Sources: []configmodel.ProjectDetailRelatedViewSource{
		{ID: related, Name: "已关联", RelationID: relationID, Direction: "outbound"},
		{ID: direct, Name: "同项目常规缺陷", TypeID: kind, WorkflowIDs: []string{ordinary},
			Filter: &viewsmodel.RecordQueryFilter{FieldID: "include", Operator: "eq", Value: json.RawMessage(`true`)}},
		{ID: restricted, Name: "内部缺陷", TypeID: kind, WorkflowIDs: []string{ordinary},
			Filter: &viewsmodel.RecordQueryFilter{FieldID: "internal", Operator: "eq", Value: json.RawMessage(`true`)}},
	}, Columns: []configmodel.ProjectRelatedViewColumn{
		{Kind: "title"}, {Kind: "status"},
		{Kind: "field", ID: "rank", Name: "顺序", FieldKind: "number", Mappings: []configmodel.ProjectRelatedViewColumnMapping{
			{SourceID: related, FieldID: "rank-value"}, {SourceID: direct, FieldID: "rank-value"},
		}},
		{Kind: "field", ID: "internal-mark", Name: "内部标记", FieldKind: "boolean", Mappings: []configmodel.ProjectRelatedViewColumnMapping{
			{SourceID: direct, FieldID: "internal"}, {SourceID: restricted, FieldID: "internal"},
		}},
	}}
	config := configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{{ID: kind, Key: kind, Name: "缺陷", DetailFormID: formID, Visibility: "participants",
			WorkflowIDs: []string{ordinary, urgent}, DefaultWorkflowID: ordinary, RoleIDs: []string{reviewer},
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "rank-value"}, {FieldID: "include"}, {FieldID: "internal", ReadRoleIDs: []string{reviewer}}},
		}},
		Workflows: []configmodel.ProjectWorkflow{workflow(ordinary, "常规流程"), workflow(urgent, "加急流程")},
		Roles:     []configmodel.ProjectRoleDefinition{{ID: reviewer, Key: reviewer, Name: "评审人"}},
		Fields: []configmodel.ProjectField{
			{ID: "rank-value", Key: "rank", Name: "顺序值", Kind: "number"},
			{ID: "include", Key: "include", Name: "纳入汇总", Kind: "boolean"},
			{ID: "internal", Key: "internal", Name: "内部标记", Kind: "boolean"},
		},
		Relations: []configmodel.Relation{{ID: relationID, Name: "关联缺陷", ReverseName: "来源缺陷", SourceTypeID: kind, TargetTypeID: kind}},
		Forms: []configmodel.ProjectForm{{ID: formID, Key: formID, Name: "缺陷详情", Context: "detail", TypeID: kind,
			DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "related-tab", Name: "关联", RelatedViews: []configmodel.ProjectDetailRelatedView{view}}}},
		}},
	}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "类型来源工作空间")
	must(t, err)
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "类型来源项目", SpaceID: space.ID}, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	otherProject, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "同空间其他项目", SpaceID: space.ID}, release)
	must(t, err)
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, admin, otherProject.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: "其他项目缺陷",
		Values: map[string]json.RawMessage{"include": json.RawMessage(`true`)}}, "")
	must(t, err)
	create := func(actor testworld.Actor, title, flow, at, values string) workitemmodel.Record {
		t.Helper()
		var fields map[string]json.RawMessage
		must(t, json.Unmarshal([]byte(values), &fields))
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, Values: fields, WorkflowID: flow}, "")
		must(t, err)
		_, err = db.ExecContext(ctx, `UPDATE records SET created_at = $1::timestamptz WHERE (tenant_id,project_id,id) = ($2,$3,$4)`,
			at, admin.TenantID, project.ID, record.ID)
		must(t, err)
		return record
	}
	anchor := create(editor, "锚点", ordinary, "2025-01-01", `{"include":true,"rank-value":50}`)
	linked := create(editor, "已关联", ordinary, "2025-01-02", `{"include":true,"rank-value":10}`)
	unlinked := create(editor, "未关联", ordinary, "2025-01-03", `{"include":true,"rank-value":20}`)
	create(editor, "不满足工作流", urgent, "2025-01-04", `{"include":true,"rank-value":100}`)
	create(editor, "不满足条件", ordinary, "2025-01-05", `{"include":false,"rank-value":100}`)
	privateMatch := create(editor, "命中受限字段", ordinary, "2025-01-06", `{"include":false,"rank-value":100}`)
	create(admin, "无权查看的工作项", ordinary, "2025-01-07", `{"include":true,"rank-value":100}`)
	archived := create(editor, "已归档", ordinary, "2025-01-08", `{"include":true,"rank-value":100}`)
	deleted := create(editor, "已删除", ordinary, "2025-01-09", `{"include":true,"rank-value":100}`)
	for _, item := range []workitemmodel.Record{linked, privateMatch} {
		_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
			Values: map[string]json.RawMessage{"internal": json.RawMessage(`true`)}})
		must(t, err)
	}
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	must(t, repo.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, deleted.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, deleted.ID)))
	_, err = repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, editor), project.ID, workitemmodel.CreateLinkInput{RelationID: relationID, SourceID: anchor.ID, TargetID: linked.ID})
	must(t, err)
	read := func(actor testworld.Actor, cursor string, limit int) workitemfixture.RecordRelatedViewPage {
		t.Helper()
		page, err := repo.WorkItems.ReadRecordRelatedView(ctx, workItemActorForAPITest(t, actor), project.ID, anchor.ID, viewID, workitemmodel.RecordPageQuery{Cursor: cursor, Limit: limit})
		must(t, err)
		return page
	}
	first := read(editor, "", 2)
	if len(first.Items) != 2 || first.Items[0].RecordID != unlinked.ID || first.Items[1].RecordID != linked.ID || first.NextCursor == "" {
		t.Fatalf("combined source rows lost order, visibility, or page boundaries: %+v", first)
	}
	if row := first.Items[1]; !slices.Equal(row.SourceIDs, []string{related, direct}) || row.StatusLabel != "待处理" || string(row.Values["rank"]) != "10" || row.Values["internal-mark"] != nil {
		t.Fatalf("combined row lost source order or authorized fields: %+v", row)
	}
	second := read(editor, first.NextCursor, 2)
	if len(second.Items) != 1 || second.Items[0].RecordID != anchor.ID || second.NextCursor != "" {
		t.Fatalf("direct type source did not include its matching anchor exactly once: %+v", second)
	}
	if allowed := read(admin, "", 20); len(allowed.Items) != 5 || !slices.ContainsFunc(allowed.Columns, func(column workitemfixture.RecordRelatedViewColumn) bool {
		return column.ID == "internal-mark"
	}) {
		t.Fatalf("authorized reads failed to match the private condition or project the private field: %+v", allowed)
	}
	query := workitemfixture.RecordRelatedViewQuery{RecordPageQuery: workitemmodel.RecordPageQuery{Limit: 1}, SortColumnID: "rank", SortDirection: "desc", GroupColumnID: "status",
		Filter: &viewsmodel.RecordQueryFilter{FieldID: "rank", Operator: "gte", Value: json.RawMessage(`20`)}}
	queried, err := repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, viewID, query)
	must(t, err)
	if len(queried.Items) != 1 || queried.Items[0].RecordID != anchor.ID || queried.Items[0].GroupLabel != "待处理" || queried.NextCursor == "" ||
		slices.ContainsFunc(queried.OperationColumns, func(column workitemfixture.RecordRelatedViewColumn) bool { return column.ID == "internal-mark" }) {
		t.Fatalf("mapped operations did not preserve source visibility, filtering, or sorting: %+v", queried)
	}
	query.Cursor = queried.NextCursor
	queried, err = repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, viewID, query)
	must(t, err)
	if len(queried.Items) != 1 || queried.Items[0].RecordID != unlinked.ID || queried.NextCursor != "" {
		t.Fatalf("mapped type source cursor lost the remaining authorized row: %+v", queried)
	}

	guard := workitemfixture.RecordLinkViewAttachGuard{ViewID: viewID, SourceID: direct, ExpectedConfigRevision: first.ConfigRevision,
		ExpectedFormID: first.FormID, ExpectedAnchorRevision: first.AnchorRevision}
	_, err = repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: viewID, SourceID: direct})
	requireDomainError(t, err, http.StatusNotFound, "record_link_view_not_found")
	_, err = repo.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, workitemfixture.RecordLinkCandidateQuery{ViewID: viewID, SourceID: direct})
	requireDomainError(t, err, http.StatusNotFound, "record_link_view_not_found")
	_, err = repo.WorkItems.LocalRelatedViewCreateOptions(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, viewID, direct)
	requireDomainError(t, err, http.StatusNotFound, "record_link_view_not_found")
	_, err = repo.WorkItems.BatchCreateRecordLinksFromView(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, guard, []string{unlinked.ID})
	requireDomainError(t, err, http.StatusNotFound, "record_link_view_not_found")
	const deniedTitle = "不得通过查询来源创建"
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: deniedTitle,
		ExpectedConfigRevision: &guard.ExpectedConfigRevision, InitialLinks: []workitemmodel.CreateRecordInitialLink{{
			RelationID: relationID, RecordID: anchor.ID, Direction: "reverse", ViewID: viewID, SourceID: direct,
			ExpectedFormID: guard.ExpectedFormID, ExpectedAnchorRevision: guard.ExpectedAnchorRevision,
		}},
	}, "type-source-denied")
	requireDomainError(t, err, http.StatusNotFound, "record_link_view_not_found")
	var count int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE (tenant_id,project_id,title) = ($1,$2,$3)`,
		admin.TenantID, project.ID, deniedTitle).Scan(&count))
	if count != 0 {
		t.Fatalf("guarded creation left %d records after rejecting its type source", count)
	}
	links, err := repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{RelationID: relationID, Direction: "outbound"})
	must(t, err)
	if len(links.Items) != 1 || links.Items[0].Record.ID != linked.ID {
		t.Fatalf("type query created a relationship: %+v", links)
	}
}

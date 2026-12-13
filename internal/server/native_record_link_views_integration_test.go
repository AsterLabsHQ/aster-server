package server_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestRecordDetailRelatedViewsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reviewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "关系布局发布空间")
	must(t, err)
	const viewID = "issues"
	const emptyViewID = "missing-review"
	const sourceID = "primary"
	columns := []configmodel.ProjectRelatedViewColumn{{Kind: "title"},
		{Kind: "field", ID: "customer-summary", Name: "客户摘要", FieldKind: "text", Mappings: []configmodel.ProjectRelatedViewColumnMapping{{SourceID: sourceID, FieldID: "public-note"}}},
		{Kind: "field", ID: "private-note", Name: "复核备注", FieldKind: "text", Mappings: []configmodel.ProjectRelatedViewColumnMapping{{SourceID: sourceID, FieldID: "private-note"}}},
	}
	filter := &viewsmodel.RecordQueryFilter{Any: []viewsmodel.RecordQueryFilter{
		{FieldID: "public-note", Operator: "eq", Value: json.RawMessage(`"公开"`)},
		{FieldID: "private-note", Operator: "eq", Value: json.RawMessage(`"仅复核人"`)},
	}}
	source := func(filter *viewsmodel.RecordQueryFilter) []configmodel.ProjectDetailRelatedViewSource {
		return []configmodel.ProjectDetailRelatedViewSource{{ID: sourceID, Name: "需求关联缺陷", RelationID: "fixes", Direction: "outbound", Filter: filter}}
	}
	config := configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", DetailFormID: "req-detail"},
			{ID: "issue", Key: "issue", Name: "缺陷", WorkflowIDs: []string{"verify"}, DefaultWorkflowID: "verify",
				RoleIDs: []string{"reviewer"}, FieldBindings: []configmodel.ProjectFieldBinding{
					{FieldID: "public-note"}, {FieldID: "private-note", ReadRoleIDs: []string{"reviewer"}},
				}},
		},
		Roles: []configmodel.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "复核人"}},
		Fields: []configmodel.ProjectField{
			{ID: "public-note", Key: "public-note", Name: "外部备注", Kind: "text"},
			{ID: "private-note", Key: "private-note", Name: "复核备注", Kind: "text"},
		},
		Workflows: []configmodel.ProjectWorkflow{{ID: "verify", Key: "verify", Name: "复核流程", InitialStatusID: "open",
			Statuses: []configmodel.WorkflowStatus{{ID: "open", Name: "原版待检", Category: "todo"}},
		}},
		Relations: []configmodel.Relation{{ID: "fixes", Name: "涉及缺陷", ReverseName: "所属需求", SourceTypeID: "request", TargetTypeID: "issue"}},
		Forms: []configmodel.ProjectForm{{ID: "req-detail", Key: "req-detail", Name: "需求详情", Context: "detail", TypeID: "request",
			DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "issues-tab", Name: "缺陷", RelatedViews: []configmodel.ProjectDetailRelatedView{
				{ID: viewID, Name: "关联缺陷", Sources: source(filter), Columns: columns},
				{ID: emptyViewID, Name: "待补复核备注", Sources: source(&viewsmodel.RecordQueryFilter{FieldID: "private-note", Operator: "is_empty"}), Columns: columns},
			}}}},
		}},
	}
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "关系布局验证", SpaceID: space.ID}, release)
	must(t, err)
	for _, actor := range []testworld.Actor{reviewer, viewer} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, "viewer")
		must(t, err)
	}
	anchor, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "request", Title: "需求事项"}, "")
	must(t, err)
	for _, fixture := range []struct{ title, public, private string }{
		{"无需跟踪", `"归档"`, ""}, {"复核人跟踪", `"归档"`, `"仅复核人"`},
		{"缺陷甲", `"公开"`, `"仅复核人"`}, {"缺陷乙", `"公开"`, `"仅复核人"`},
	} {
		values := map[string]json.RawMessage{"public-note": json.RawMessage(fixture.public)}
		if fixture.private != "" {
			values["private-note"] = json.RawMessage(fixture.private)
		}
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: fixture.title,
			RoleAssignments: map[string][]string{"reviewer": {reviewer.MemberID}},
			Values:          values,
		}, "")
		must(t, err)
		_, err = repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateLinkInput{RelationID: "fixes", SourceID: anchor.ID, TargetID: item.ID})
		must(t, err)
	}
	form, err := repo.WorkItems.RecordDetailForm(ctx, workItemActorForAPITest(t, viewer), project.ID, anchor.ID)
	must(t, err)
	runtime, err := json.Marshal(form.DetailLayout)
	must(t, err)
	if form.DetailLayout == nil || len(form.DetailLayout.Tabs) != 1 || len(form.DetailLayout.Tabs[0].RelatedViews) != 2 ||
		len(form.DetailLayout.Tabs[0].RelatedViews[0].Columns) != 1 || bytes.Contains(runtime, []byte(`"filter"`)) {
		t.Fatalf("related-only tab was lost or raw column or filter references escaped the form: %+v", form.DetailLayout)
	}
	first, err := repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, viewer), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: viewID, SourceID: sourceID, Limit: 1})
	must(t, err)
	if first.NextCursor == "" || len(first.Items) != 1 || len(first.ViewColumns) != 2 ||
		first.ViewColumns[1].Field == nil || first.ViewColumns[1].Field.ID != "customer-summary" || first.ViewColumns[1].Field.Name != "客户摘要" ||
		string(first.Items[0].Record.Values["customer-summary"]) != `"公开"` ||
		first.Items[0].Record.Values["public-note"] != nil || first.Items[0].Record.Values["private-note"] != nil {
		t.Fatalf("unexpected viewer page: %+v", first)
	}
	_, err = repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, reviewer), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: viewID, SourceID: sourceID, Cursor: first.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, viewer), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: viewID, SourceID: sourceID, RelationID: "fixes"})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_link_query")
	reviewed, err := repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, reviewer), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: viewID, SourceID: sourceID})
	must(t, err)
	if len(reviewed.Items) != 3 || len(reviewed.ViewColumns) != 3 ||
		string(reviewed.Items[0].Record.Values["private-note"]) != `"仅复核人"` {
		t.Fatalf("linked item role did not allow its configured field: %+v", reviewed)
	}
	emptyForViewer, err := repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, viewer), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: emptyViewID, SourceID: sourceID, Limit: 1})
	must(t, err)
	if len(emptyForViewer.Items) != 0 || emptyForViewer.NextCursor != "" {
		t.Fatalf("emptiness of an unreadable field affected the viewer's items or pagination: %+v", emptyForViewer)
	}
	emptyForReviewer, err := repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, reviewer), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: emptyViewID, SourceID: sourceID})
	must(t, err)
	if len(emptyForReviewer.Items) != 1 || emptyForReviewer.Items[0].Record.Title != "无需跟踪" {
		t.Fatalf("readable empty field did not match its filter: %+v", emptyForReviewer)
	}
	ordinary, err := repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, admin), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{RelationID: "fixes"})
	must(t, err)
	if len(ordinary.Items) != 4 || len(ordinary.ViewColumns) != 0 || ordinary.Items[0].Record.Values != nil {
		t.Fatalf("ordinary relation query changed its projection: %+v", ordinary)
	}

	next, err := viewFixtureCurrentDefinition(ctx, repo, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	next.Forms[0].DetailLayout.Tabs[0].RelatedViews[0].Columns = []configmodel.ProjectRelatedViewColumn{{Kind: "title"}, {Kind: "status"}}
	next.Workflows[0].Statuses[0].Name = "新版待检"
	newRelease := publishViewFixtureTemplate(t, repo, admin, space.ID, next)
	stillFirst, err := repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, viewer), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: viewID, SourceID: sourceID, Cursor: first.NextCursor, Limit: 1})
	must(t, err)
	if len(stillFirst.Items) != 1 || stillFirst.Items[0].Record.ID == first.Items[0].Record.ID || len(stillFirst.ViewColumns) != 2 ||
		string(stillFirst.Items[0].Record.Values["customer-summary"]) != `"公开"` || stillFirst.NextCursor != "" {
		t.Fatalf("an unadopted release changed the cursor or projection: %+v", stillFirst)
	}
	_, err = publishViewFixtureTemplateToProject(t, ctx, repo, admin, project.ID, newRelease)
	must(t, err)
	_, err = repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, viewer), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: viewID, SourceID: sourceID, Cursor: first.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	updated, err := repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, viewer), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: viewID, SourceID: sourceID})
	must(t, err)
	if len(updated.ViewColumns) != 2 || updated.ViewColumns[1].Kind != "status" ||
		updated.Items[0].Record.Values != nil || updated.Items[0].Record.StatusLabel != "原版待检" {
		t.Fatalf("project adoption did not install the new columns: %+v", updated)
	}
}

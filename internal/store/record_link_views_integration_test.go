package store_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestRecordDetailRelatedViewsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reviewer := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "关系布局发布空间")
	must(t, err)
	const viewID = "issues"
	const emptyViewID = "missing-review"
	const sourceID = "primary"
	columns := []store.ProjectRelatedViewColumn{{Kind: "title"},
		{Kind: "field", ID: "customer-summary", Name: "客户摘要", FieldKind: "text", Mappings: []store.ProjectRelatedViewColumnMapping{{SourceID: sourceID, FieldID: "public-note"}}},
		{Kind: "field", ID: "private-note", Name: "复核备注", FieldKind: "text", Mappings: []store.ProjectRelatedViewColumnMapping{{SourceID: sourceID, FieldID: "private-note"}}},
	}
	filter := &store.RecordQueryFilter{Any: []store.RecordQueryFilter{
		{FieldID: "public-note", Operator: "eq", Value: json.RawMessage(`"公开"`)},
		{FieldID: "private-note", Operator: "eq", Value: json.RawMessage(`"仅复核人"`)},
	}}
	source := func(filter *store.RecordQueryFilter) []store.ProjectDetailRelatedViewSource {
		return []store.ProjectDetailRelatedViewSource{{ID: sourceID, Name: "需求关联缺陷", RelationID: "fixes", Direction: "outbound", Filter: filter}}
	}
	config := store.ProjectDefinition{Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", DetailFormID: "req-detail"},
			{ID: "issue", Key: "issue", Name: "缺陷", WorkflowIDs: []string{"verify"}, DefaultWorkflowID: "verify",
				RoleIDs: []string{"reviewer"}, FieldBindings: []store.ProjectFieldBinding{
					{FieldID: "public-note"}, {FieldID: "private-note", ReadRoleIDs: []string{"reviewer"}},
				}},
		},
		Roles: []store.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "复核人"}},
		Fields: []store.ProjectField{
			{ID: "public-note", Key: "public-note", Name: "外部备注", Kind: "text"},
			{ID: "private-note", Key: "private-note", Name: "复核备注", Kind: "text"},
		},
		Workflows: []store.ProjectWorkflow{{ID: "verify", Key: "verify", Name: "复核流程", InitialStatusID: "open",
			Statuses: []store.WorkflowStatus{{ID: "open", Name: "原版待检", Category: "todo"}},
		}},
		Relations: []store.Relation{{ID: "fixes", Name: "涉及缺陷", ReverseName: "所属需求", SourceTypeID: "request", TargetTypeID: "issue"}},
		Forms: []store.ProjectForm{{ID: "req-detail", Key: "req-detail", Name: "需求详情", Context: "detail", TypeID: "request",
			DetailLayout: &store.ProjectDetailLayout{Tabs: []store.ProjectDetailLayoutTab{{ID: "issues-tab", Name: "缺陷", RelatedViews: []store.ProjectDetailRelatedView{
				{ID: viewID, Name: "关联缺陷", Sources: source(filter), Columns: columns},
				{ID: emptyViewID, Name: "待补复核备注", Sources: source(&store.RecordQueryFilter{FieldID: "private-note", Operator: "is_empty"}), Columns: columns},
			}}}},
		}},
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "关系布局验证", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, actor := range []store.Principal{reviewer, viewer} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "viewer")
		must(t, err)
	}
	anchor, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "request", Title: "需求事项"}, "")
	must(t, err)
	for _, fixture := range []struct{ title, public, private string }{
		{"无需跟踪", `"归档"`, ""}, {"复核人跟踪", `"归档"`, `"仅复核人"`},
		{"缺陷甲", `"公开"`, `"仅复核人"`}, {"缺陷乙", `"公开"`, `"仅复核人"`},
	} {
		values := map[string]json.RawMessage{"public-note": json.RawMessage(fixture.public)}
		if fixture.private != "" {
			values["private-note"] = json.RawMessage(fixture.private)
		}
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "issue", Title: fixture.title,
			RoleAssignments: map[string][]string{"reviewer": {reviewer.MemberID}},
			Values:          values,
		}, "")
		must(t, err)
		_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(admin), project.ID, store.CreateLinkInput{RelationID: "fixes", SourceID: anchor.ID, TargetID: item.ID})
		must(t, err)
	}
	form, err := readWorkItemRecordDetailForm(repo, ctx, viewer, project.ID, anchor.ID)
	must(t, err)
	runtime, err := json.Marshal(form.DetailLayout)
	must(t, err)
	if form.DetailLayout == nil || len(form.DetailLayout.Tabs) != 1 || len(form.DetailLayout.Tabs[0].RelatedViews) != 2 ||
		len(form.DetailLayout.Tabs[0].RelatedViews[0].Columns) != 1 || bytes.Contains(runtime, []byte(`"filter"`)) {
		t.Fatalf("related-only tab was lost or raw column or filter references escaped the form: %+v", form.DetailLayout)
	}
	first, err := workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(viewer), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: viewID, SourceID: sourceID, Limit: 1})
	must(t, err)
	if first.NextCursor == "" || len(first.Items) != 1 || len(first.ViewColumns) != 2 ||
		first.ViewColumns[1].Field == nil || first.ViewColumns[1].Field.ID != "customer-summary" || first.ViewColumns[1].Field.Name != "客户摘要" ||
		string(first.Items[0].Record.Values["customer-summary"]) != `"公开"` ||
		first.Items[0].Record.Values["public-note"] != nil || first.Items[0].Record.Values["private-note"] != nil {
		t.Fatalf("unexpected viewer page: %+v", first)
	}
	_, err = workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(reviewer), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: viewID, SourceID: sourceID, Cursor: first.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(viewer), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: viewID, SourceID: sourceID, RelationID: "fixes"})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_link_query")
	reviewed, err := workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(reviewer), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: viewID, SourceID: sourceID})
	must(t, err)
	if len(reviewed.Items) != 3 || len(reviewed.ViewColumns) != 3 ||
		string(reviewed.Items[0].Record.Values["private-note"]) != `"仅复核人"` {
		t.Fatalf("linked item role did not allow its configured field: %+v", reviewed)
	}
	emptyForViewer, err := workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(viewer), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: emptyViewID, SourceID: sourceID, Limit: 1})
	must(t, err)
	if len(emptyForViewer.Items) != 0 || emptyForViewer.NextCursor != "" {
		t.Fatalf("emptiness of an unreadable field affected the viewer's items or pagination: %+v", emptyForViewer)
	}
	emptyForReviewer, err := workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(reviewer), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: emptyViewID, SourceID: sourceID})
	must(t, err)
	if len(emptyForReviewer.Items) != 1 || emptyForReviewer.Items[0].Record.Title != "无需跟踪" {
		t.Fatalf("readable empty field did not match its filter: %+v", emptyForReviewer)
	}
	ordinary, err := workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(admin), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{RelationID: "fixes"})
	must(t, err)
	if len(ordinary.Items) != 4 || len(ordinary.ViewColumns) != 0 || ordinary.Items[0].Record.Values != nil {
		t.Fatalf("ordinary relation query changed its projection: %+v", ordinary)
	}

	next, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	next.Forms[0].DetailLayout.Tabs[0].RelatedViews[0].Columns = []store.ProjectRelatedViewColumn{{Kind: "title"}, {Kind: "status"}}
	next.Workflows[0].Statuses[0].Name = "新版待检"
	newRelease := publishDefinitionFixture(t, repo, admin, space.ID, next)
	stillFirst, err := workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(viewer), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: viewID, SourceID: sourceID, Cursor: first.NextCursor, Limit: 1})
	must(t, err)
	if len(stillFirst.Items) != 1 || stillFirst.Items[0].Record.ID == first.Items[0].Record.ID || len(stillFirst.ViewColumns) != 2 ||
		string(stillFirst.Items[0].Record.Values["customer-summary"]) != `"公开"` || stillFirst.NextCursor != "" {
		t.Fatalf("an unadopted release changed the cursor or projection: %+v", stillFirst)
	}
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, first.ConfigRevision, newRelease.Revision)
	must(t, err)
	_, err = workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(viewer), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: viewID, SourceID: sourceID, Cursor: first.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	updated, err := workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(viewer), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{ViewID: viewID, SourceID: sourceID})
	must(t, err)
	if len(updated.ViewColumns) != 2 || updated.ViewColumns[1].Kind != "status" ||
		updated.Items[0].Record.Values != nil || updated.Items[0].Record.StatusLabel != "原版待检" {
		t.Fatalf("project adoption did not install the new columns: %+v", updated)
	}
}

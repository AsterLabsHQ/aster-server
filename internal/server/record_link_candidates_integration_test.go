package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordLinkCandidatesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "关联视图候选空间")
	must(t, err)
	const sourceID = "primary"
	makeForm := func(id, kind, direction string, filter *workitemmodel.RecordQueryFilter) configmodel.ProjectForm {
		return configmodel.ProjectForm{ID: id, Key: id, Name: id, Context: "detail", TypeID: kind,
			DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "association", Name: "关联", RelatedViews: []configmodel.ProjectDetailRelatedView{{
				ID: "association", Name: "待跟踪", Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}},
				Sources: []configmodel.ProjectDetailRelatedViewSource{{ID: sourceID, Name: "本项目事项", RelationID: "followup", Direction: direction, Filter: filter}},
			}}}}},
		}
	}
	filter := &workitemmodel.RecordQueryFilter{Any: []workitemmodel.RecordQueryFilter{
		{FieldID: "review", Operator: "eq", Value: json.RawMessage(`"include"`)},
		{FieldID: "private-note", Operator: "eq", Value: json.RawMessage(`"include"`)},
	}}
	config := configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", DetailFormID: "request-detail"},
			{ID: "issue", Key: "issue", Name: "缺陷", DetailFormID: "issue-detail", Visibility: "participants", RoleIDs: []string{"reviewer"},
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "category"}, {FieldID: "review"}, {FieldID: "private-note", ReadRoleIDs: []string{"reviewer"}}}},
		},
		Roles: []configmodel.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "评审"}},
		Fields: []configmodel.ProjectField{
			{ID: "category", Key: "category", Name: "分类", Kind: "select", Options: []configmodel.Option{{ID: "open", Label: "待跟踪"}, {ID: "closed", Label: "已结束"}}},
			{ID: "review", Key: "review", Name: "评审", Kind: "text"},
			{ID: "private-note", Key: "private-note", Name: "评审人备注", Kind: "text"},
		},
		Relations: []configmodel.Relation{{ID: "followup", Name: "待跟踪", ReverseName: "需求", SourceTypeID: "request", TargetTypeID: "issue",
			TargetFieldID: "category", TargetOptionID: "open"}},
		Forms: []configmodel.ProjectForm{makeForm("request-detail", "request", "outbound", filter), makeForm("issue-detail", "issue", "inbound", nil)},
	}
	release := publishAPITestTemplate(t, world, admin, space.ID, config)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{Name: "关联候选", SpaceID: space.ID}, release)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	create := func(input workitemmodel.CreateWorkItemInput) workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, input, "")
		must(t, err)
		return record
	}
	anchor := create(workitemmodel.CreateWorkItemInput{TypeID: "request", Title: "需求 A"})
	secondAnchor := create(workitemmodel.CreateWorkItemInput{TypeID: "request", Title: "需求 B"})
	issue := func(title, category, review, private string, visible bool) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: title, Values: map[string]json.RawMessage{
			"category": json.RawMessage(`"` + category + `"`), "review": json.RawMessage(`"` + review + `"`), "private-note": json.RawMessage(`"` + private + `"`),
		}}
		if visible {
			input.AssigneeIDs = []string{editor.MemberID}
		}
		return create(input)
	}
	first := issue("候选 A", "open", "include", "ok", true)
	second := issue("候选 B", "open", "include", "ok", true)
	privateOnly := issue("私密规则候选", "open", "exclude", "include", true)
	wrongCategory := issue("分类不符候选", "closed", "include", "ok", true)
	issue("公开规则不符候选", "open", "exclude", "exclude", true)
	issue("工作项不可见候选", "open", "include", "ok", false)
	alreadyLinked := issue("已关联候选", "open", "include", "ok", true)
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateLinkInput{RelationID: "followup", SourceID: anchor.ID, TargetID: alreadyLinked.ID})
	must(t, err)
	list := func(actor testworld.Actor, recordID string, input workitemmodel.RecordLinkCandidateQuery) workitemmodel.RecordLinkCandidatePage {
		t.Helper()
		page, err := world.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, actor), project.ID, recordID, input)
		must(t, err)
		return page
	}
	query := workitemmodel.RecordLinkCandidateQuery{ViewID: "association", SourceID: sourceID, Search: "候选", Limit: 1}
	page := list(editor, anchor.ID, query)
	if len(page.Items) != 1 || page.Items[0].ID != second.ID || page.NextCursor == "" || page.AdjustmentSearchAvailable {
		t.Fatalf("unexpected first candidate page: %+v", page)
	}
	adjustOR := query
	adjustOR.Adjustable = true
	_, err = world.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, adjustOR)
	requireDomainError(t, err, http.StatusConflict, "related_view_adjustment_unsupported")
	query.Cursor = page.NextCursor
	next := list(editor, anchor.ID, query)
	if len(next.Items) != 1 || next.Items[0].ID != first.ID || next.NextCursor != "" {
		t.Fatalf("filter, classification, row visibility or existing link changed paging: %+v", next)
	}
	_, err = world.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, admin), project.ID, anchor.ID, query)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	changedSearch := query
	changedSearch.Search = "私密"
	_, err = world.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, changedSearch)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	changedSearch.Cursor = ""
	if result := list(admin, anchor.ID, changedSearch); len(result.Items) != 1 || result.Items[0].ID != privateOnly.ID {
		t.Fatalf("the readable private field did not match: %+v", result)
	}
	if result := list(editor, anchor.ID, changedSearch); len(result.Items) != 0 {
		t.Fatalf("an unreadable field leaked via candidates: %+v", result)
	}
	inbound := list(editor, alreadyLinked.ID, workitemmodel.RecordLinkCandidateQuery{ViewID: query.ViewID, SourceID: sourceID})
	if len(inbound.Items) != 1 || inbound.Items[0].ID != secondAnchor.ID {
		t.Fatalf("reverse view did not exclude the already linked source: %+v", inbound)
	}
	if result := list(editor, wrongCategory.ID, workitemmodel.RecordLinkCandidateQuery{ViewID: query.ViewID, SourceID: sourceID}); len(result.Items) != 0 {
		t.Fatalf("reverse view accepted an invalid anchor classification: %+v", result)
	}
	_, err = world.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, viewer), project.ID, anchor.ID, workitemmodel.RecordLinkCandidateQuery{ViewID: query.ViewID, SourceID: sourceID})
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite}
	credential := installLinkTestApplication(t, world, admin, project, "关联候选应用", "editor", scopes)
	app := issueEventTestPrincipal(t, world, credential, scopes)
	writeOnly := issueEventTestPrincipal(t, world, credential, []string{openplatformbiz.ApplicationScopeWorkItemsWrite})
	if result := list(app, anchor.ID, workitemmodel.RecordLinkCandidateQuery{ViewID: query.ViewID, SourceID: sourceID}); len(result.Items) != 0 {
		t.Fatalf("app editor accessing candidates obtained rows restricted to participants: %+v", result)
	}
	_, err = world.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, writeOnly), project.ID, anchor.ID, workitemmodel.RecordLinkCandidateQuery{ViewID: query.ViewID, SourceID: sourceID})
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	readOnlyApp := issueEventTestPrincipal(t, world, credential, []string{openplatformbiz.ApplicationScopeWorkItemsRead})
	_, err = world.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, readOnlyApp), project.ID, anchor.ID, workitemmodel.RecordLinkCandidateQuery{ViewID: query.ViewID, SourceID: sourceID})
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, project.ID))
	_, err = world.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, app), project.ID, anchor.ID, workitemmodel.RecordLinkCandidateQuery{ViewID: query.ViewID, SourceID: sourceID})
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	definitionDraft, err := world.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	changedDraft := definitionDraft.Configuration
	changedDraft.Forms[0].DetailLayout.Tabs[0].RelatedViews[0].Name = "待跟踪新版本"
	updatedRelease := publishAPITestTemplate(t, world, admin, space.ID, changedDraft)
	_, err = publishViewFixtureTemplateToProject(t, ctx, world, admin, project.ID, updatedRelease)
	must(t, err)
	_, err = world.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, query)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "viewer")
	must(t, err)
	_, err = world.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, query)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
}

func TestAdjustableRecordLinkCandidatesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "可调整候选空间")
	must(t, err)
	const viewID, sourceID, relationID = "adjustable-issues", "primary", "followup"
	view := func(id string, filter workitemmodel.RecordQueryFilter) configmodel.ProjectDetailRelatedView {
		return configmodel.ProjectDetailRelatedView{ID: id, Name: id, Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}},
			Sources: []configmodel.ProjectDetailRelatedViewSource{{ID: sourceID, Name: "本项目缺陷", RelationID: relationID, Direction: "outbound", Filter: &filter}}}
	}
	config := configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", DetailFormID: "request-detail"},
			{ID: "issue", Key: "issue", Name: "缺陷", Visibility: "participants", RoleIDs: []string{"reviewer"},
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "category"}, {FieldID: "review", WriteRoleIDs: []string{"reviewer"}}},
				VisibilityRules: []configmodel.WorkItemVisibilityRule{{ID: "review-participants", Name: "通过评审限参与者", Match: "all", Participants: true,
					Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: "review", Operator: "equals", Value: json.RawMessage(`"include"`)}}}}},
		},
		Roles: []configmodel.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "评审"}},
		Fields: []configmodel.ProjectField{
			{ID: "category", Key: "category", Name: "分类", Kind: "select", Options: []configmodel.Option{{ID: "open", Label: "待跟踪"}, {ID: "closed", Label: "已结束"}}},
			{ID: "review", Key: "review", Name: "评审", Kind: "text"},
		},
		Relations: []configmodel.Relation{{ID: relationID, Name: "待跟踪", ReverseName: "需求", SourceTypeID: "request", TargetTypeID: "issue",
			TargetFieldID: "category", TargetOptionID: "open"}},
		Forms: []configmodel.ProjectForm{{ID: "request-detail", Key: "request-detail", Name: "需求详情", Context: "detail", TypeID: "request",
			DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "related", Name: "关联", RelatedViews: []configmodel.ProjectDetailRelatedView{
				view(viewID, workitemmodel.RecordQueryFilter{FieldID: "review", Operator: "eq", Value: json.RawMessage(`"include"`)}),
				view("selector-conflict", workitemmodel.RecordQueryFilter{FieldID: "category", Operator: "eq", Value: json.RawMessage(`"closed"`)}),
				view("text-contains", workitemmodel.RecordQueryFilter{FieldID: "review", Operator: "contains", Value: json.RawMessage(`"include"`)}),
			}}}},
		}},
	}
	release := publishAPITestTemplate(t, world, admin, space.ID, config)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{Name: "可调整关联候选", SpaceID: space.ID}, release)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	anchor, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "request", Title: "需求"}, "")
	must(t, err)
	issue := func(title, category, decision string, visible, writable bool) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: title, Values: map[string]json.RawMessage{
			"category": json.RawMessage(`"` + category + `"`), "review": json.RawMessage(`"` + decision + `"`),
		}}
		if visible {
			input.AssigneeIDs = []string{editor.MemberID}
		}
		if writable {
			input.RoleAssignments = map[string][]string{"reviewer": {editor.MemberID}}
		}
		record, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, input, "")
		must(t, err)
		return record
	}
	matching := issue("候选 已匹配", "open", "include", true, false)
	fixable := issue("候选 可调整", "open", "exclude", true, true)
	issue("候选 分类不符", "closed", "exclude", true, true)
	issue("候选 不可见", "open", "include", false, false)
	alreadyLinked := issue("候选 已关联", "open", "include", true, false)
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateLinkInput{RelationID: relationID, SourceID: anchor.ID, TargetID: alreadyLinked.ID})
	must(t, err)
	for i := range 50 {
		issue(fmt.Sprintf("候选 不可修改 %d", i), "open", "exclude", true, false)
	}
	query := workitemmodel.RecordLinkCandidateQuery{ViewID: viewID, SourceID: sourceID, Search: "候选", Limit: 1}
	list := func(input workitemmodel.RecordLinkCandidateQuery) workitemmodel.RecordLinkCandidatePage {
		t.Helper()
		page, err := world.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, input)
		must(t, err)
		return page
	}
	filtered := list(query)
	if !filtered.AdjustmentSearchAvailable || len(filtered.Items) != 1 || filtered.Items[0].ID != matching.ID ||
		filtered.Items[0].RequiresAdjustment || filtered.NextCursor != "" {
		t.Fatalf("default search included nonmatching candidates or lost the capability: %+v", filtered)
	}
	adjusted := query
	adjusted.Adjustable, adjusted.Search = true, " "
	_, err = world.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, adjusted)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_search")
	adjusted.Search = query.Search
	first := list(adjusted)
	if !first.AdjustmentSearchAvailable || len(first.Items) != 0 || first.NextCursor == "" {
		t.Fatalf("a bounded empty page must retain its raw continuation: %+v", first)
	}
	query.Cursor = first.NextCursor
	_, err = world.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, query)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	adjusted.Cursor = first.NextCursor
	second := list(adjusted)
	if len(second.Items) != 1 || second.Items[0].ID != fixable.ID || !second.Items[0].RequiresAdjustment || second.NextCursor == "" {
		t.Fatalf("next page skipped lookahead or lost the adjustment marker: %+v", second)
	}
	adjusted.Cursor = second.NextCursor
	last := list(adjusted)
	if len(last.Items) != 1 || last.Items[0].ID != matching.ID || last.Items[0].RequiresAdjustment || last.NextCursor != "" {
		t.Fatalf("a matching candidate was duplicated or lost across adjusted pages: %+v", last)
	}
	conflict := list(workitemmodel.RecordLinkCandidateQuery{ViewID: "selector-conflict", SourceID: sourceID, Search: "已匹配", Adjustable: true})
	if len(conflict.Items) != 0 || conflict.NextCursor != "" {
		t.Fatalf("candidate search proposed clearing native relation classification: %+v", conflict)
	}
	contains := list(workitemmodel.RecordLinkCandidateQuery{ViewID: "text-contains", SourceID: sourceID, Search: "已匹配"})
	if contains.AdjustmentSearchAvailable || len(contains.Items) != 1 || contains.Items[0].ID != matching.ID {
		t.Fatalf("text containment falsely advertised adjustments or changed normal matching: %+v", contains)
	}
	unchanged, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, fixable.ID)
	must(t, err)
	if unchanged.Revision != fixable.Revision || string(unchanged.Values["review"]) != `"exclude"` {
		t.Fatalf("candidate search wrote prospectively adjusted field values: %+v", unchanged)
	}
}

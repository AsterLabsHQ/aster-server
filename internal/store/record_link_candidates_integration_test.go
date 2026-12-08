package store_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestRecordLinkCandidatesOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "关联视图候选空间")
	must(t, err)
	const sourceID = "primary"
	makeForm := func(id, kind, direction string, filter *store.RecordQueryFilter) store.ProjectForm {
		return store.ProjectForm{ID: id, Key: id, Name: id, Context: "detail", TypeID: kind,
			DetailLayout: &store.ProjectDetailLayout{Tabs: []store.ProjectDetailLayoutTab{{ID: "association", Name: "关联", RelatedViews: []store.ProjectDetailRelatedView{{
				ID: "association", Name: "待跟踪", Columns: []store.ProjectRelatedViewColumn{{Kind: "title"}},
				Sources: []store.ProjectDetailRelatedViewSource{{ID: sourceID, Name: "本项目事项", RelationID: "followup", Direction: direction, Filter: filter}},
			}}}}},
		}
	}
	filter := &store.RecordQueryFilter{Any: []store.RecordQueryFilter{
		{FieldID: "review", Operator: "eq", Value: json.RawMessage(`"include"`)},
		{FieldID: "private-note", Operator: "eq", Value: json.RawMessage(`"include"`)},
	}}
	config := store.ProjectDefinition{Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", DetailFormID: "request-detail"},
			{ID: "issue", Key: "issue", Name: "缺陷", DetailFormID: "issue-detail", Visibility: "participants", RoleIDs: []string{"reviewer"},
				FieldBindings: []store.ProjectFieldBinding{{FieldID: "category"}, {FieldID: "review"}, {FieldID: "private-note", ReadRoleIDs: []string{"reviewer"}}}},
		},
		Roles: []store.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "评审"}},
		Fields: []store.ProjectField{
			{ID: "category", Key: "category", Name: "分类", Kind: "select", Options: []store.Option{{ID: "open", Label: "待跟踪"}, {ID: "closed", Label: "已结束"}}},
			{ID: "review", Key: "review", Name: "评审", Kind: "text"},
			{ID: "private-note", Key: "private-note", Name: "评审人备注", Kind: "text"},
		},
		Relations: []store.Relation{{ID: "followup", Name: "待跟踪", ReverseName: "需求", SourceTypeID: "request", TargetTypeID: "issue",
			TargetFieldID: "category", TargetOptionID: "open"}},
		Forms: []store.ProjectForm{makeForm("request-detail", "request", "outbound", filter), makeForm("issue-detail", "issue", "inbound", nil)},
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "关联候选", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	create := func(input store.CreateRecordInput) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, input, "")
		must(t, err)
		return record
	}
	anchor := create(store.CreateRecordInput{TypeID: "request", Title: "需求 A"})
	secondAnchor := create(store.CreateRecordInput{TypeID: "request", Title: "需求 B"})
	issue := func(title, category, review, private string, visible bool) store.Record {
		t.Helper()
		input := store.CreateRecordInput{TypeID: "issue", Title: title, Values: map[string]json.RawMessage{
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
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(admin), project.ID, store.CreateLinkInput{RelationID: "followup", SourceID: anchor.ID, TargetID: alreadyLinked.ID})
	must(t, err)
	list := func(actor store.Principal, recordID string, input workitemfixture.RecordLinkCandidateQuery) workitemfixture.RecordLinkCandidatePage {
		t.Helper()
		page, err := workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(actor), project.ID, recordID, input)
		must(t, err)
		return page
	}
	query := workitemfixture.RecordLinkCandidateQuery{ViewID: "association", SourceID: sourceID, Search: "候选", Limit: 1}
	page := list(editor, anchor.ID, query)
	if len(page.Items) != 1 || page.Items[0].ID != second.ID || page.NextCursor == "" || page.AdjustmentSearchAvailable {
		t.Fatalf("unexpected first candidate page: %+v", page)
	}
	adjustOR := query
	adjustOR.Adjustable = true
	_, err = workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(editor), project.ID, anchor.ID, adjustOR)
	requireDomainError(t, err, http.StatusConflict, "related_view_adjustment_unsupported")
	query.Cursor = page.NextCursor
	next := list(editor, anchor.ID, query)
	if len(next.Items) != 1 || next.Items[0].ID != first.ID || next.NextCursor != "" {
		t.Fatalf("filter, classification, row visibility or existing link changed paging: %+v", next)
	}
	_, err = workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(admin), project.ID, anchor.ID, query)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	changedSearch := query
	changedSearch.Search = "私密"
	_, err = workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(editor), project.ID, anchor.ID, changedSearch)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	changedSearch.Cursor = ""
	if result := list(admin, anchor.ID, changedSearch); len(result.Items) != 1 || result.Items[0].ID != privateOnly.ID {
		t.Fatalf("the readable private field did not match: %+v", result)
	}
	if result := list(editor, anchor.ID, changedSearch); len(result.Items) != 0 {
		t.Fatalf("an unreadable field leaked via candidates: %+v", result)
	}
	inbound := list(editor, alreadyLinked.ID, workitemfixture.RecordLinkCandidateQuery{ViewID: query.ViewID, SourceID: sourceID})
	if len(inbound.Items) != 1 || inbound.Items[0].ID != secondAnchor.ID {
		t.Fatalf("reverse view did not exclude the already linked source: %+v", inbound)
	}
	if result := list(editor, wrongCategory.ID, workitemfixture.RecordLinkCandidateQuery{ViewID: query.ViewID, SourceID: sourceID}); len(result.Items) != 0 {
		t.Fatalf("reverse view accepted an invalid anchor classification: %+v", result)
	}
	_, err = workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(viewer), project.ID, anchor.ID, workitemfixture.RecordLinkCandidateQuery{ViewID: query.ViewID, SourceID: sourceID})
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	credential := installLinkTestApplication(t, repo, admin, project, "关联候选应用", "editor", scopes)
	app := issueEventTestPrincipal(t, repo, credential, scopes)
	writeOnly := issueEventTestPrincipal(t, repo, credential, []string{store.ApplicationScopeWorkItemsWrite})
	if result := list(app, anchor.ID, workitemfixture.RecordLinkCandidateQuery{ViewID: query.ViewID, SourceID: sourceID}); len(result.Items) != 0 {
		t.Fatalf("app editor accessing candidates obtained rows restricted to participants: %+v", result)
	}
	_, err = workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(writeOnly), project.ID, anchor.ID, workitemfixture.RecordLinkCandidateQuery{ViewID: query.ViewID, SourceID: sourceID})
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	readOnlyApp := issueEventTestPrincipal(t, repo, credential, []string{store.ApplicationScopeWorkItemsRead})
	_, err = workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(readOnlyApp), project.ID, anchor.ID, workitemfixture.RecordLinkCandidateQuery{ViewID: query.ViewID, SourceID: sourceID})
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, project.ID))
	_, err = workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(app), project.ID, anchor.ID, workitemfixture.RecordLinkCandidateQuery{ViewID: query.ViewID, SourceID: sourceID})
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	changedDraft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	changedDraft.Forms[0].DetailLayout.Tabs[0].RelatedViews[0].Name = "待跟踪新版本"
	updatedRelease := publishDefinitionFixture(t, repo, admin, space.ID, changedDraft)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, page.ConfigRevision, updatedRelease.Revision)
	must(t, err)
	_, err = workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(editor), project.ID, anchor.ID, query)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "viewer")
	must(t, err)
	_, err = workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(editor), project.ID, anchor.ID, query)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
}

func TestAdjustableRecordLinkCandidatesOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "可调整候选空间")
	must(t, err)
	const viewID, sourceID, relationID = "adjustable-issues", "primary", "followup"
	view := func(id string, filter store.RecordQueryFilter) store.ProjectDetailRelatedView {
		return store.ProjectDetailRelatedView{ID: id, Name: id, Columns: []store.ProjectRelatedViewColumn{{Kind: "title"}},
			Sources: []store.ProjectDetailRelatedViewSource{{ID: sourceID, Name: "本项目缺陷", RelationID: relationID, Direction: "outbound", Filter: &filter}}}
	}
	config := store.ProjectDefinition{Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", DetailFormID: "request-detail"},
			{ID: "issue", Key: "issue", Name: "缺陷", Visibility: "participants", RoleIDs: []string{"reviewer"},
				FieldBindings: []store.ProjectFieldBinding{{FieldID: "category"}, {FieldID: "review", WriteRoleIDs: []string{"reviewer"}}},
				VisibilityRules: []store.WorkItemVisibilityRule{{ID: "review-participants", Name: "通过评审限参与者", Match: "all", Participants: true,
					Conditions: []store.WorkItemVisibilityCondition{{FieldID: "review", Operator: "equals", Value: json.RawMessage(`"include"`)}}}}},
		},
		Roles: []store.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "评审"}},
		Fields: []store.ProjectField{
			{ID: "category", Key: "category", Name: "分类", Kind: "select", Options: []store.Option{{ID: "open", Label: "待跟踪"}, {ID: "closed", Label: "已结束"}}},
			{ID: "review", Key: "review", Name: "评审", Kind: "text"},
		},
		Relations: []store.Relation{{ID: relationID, Name: "待跟踪", ReverseName: "需求", SourceTypeID: "request", TargetTypeID: "issue",
			TargetFieldID: "category", TargetOptionID: "open"}},
		Forms: []store.ProjectForm{{ID: "request-detail", Key: "request-detail", Name: "需求详情", Context: "detail", TypeID: "request",
			DetailLayout: &store.ProjectDetailLayout{Tabs: []store.ProjectDetailLayoutTab{{ID: "related", Name: "关联", RelatedViews: []store.ProjectDetailRelatedView{
				view(viewID, store.RecordQueryFilter{FieldID: "review", Operator: "eq", Value: json.RawMessage(`"include"`)}),
				view("selector-conflict", store.RecordQueryFilter{FieldID: "category", Operator: "eq", Value: json.RawMessage(`"closed"`)}),
				view("text-contains", store.RecordQueryFilter{FieldID: "review", Operator: "contains", Value: json.RawMessage(`"include"`)}),
			}}}},
		}},
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "可调整关联候选", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	anchor, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "request", Title: "需求"}, "")
	must(t, err)
	issue := func(title, category, decision string, visible, writable bool) store.Record {
		t.Helper()
		input := store.CreateRecordInput{TypeID: "issue", Title: title, Values: map[string]json.RawMessage{
			"category": json.RawMessage(`"` + category + `"`), "review": json.RawMessage(`"` + decision + `"`),
		}}
		if visible {
			input.AssigneeIDs = []string{editor.MemberID}
		}
		if writable {
			input.RoleAssignments = map[string][]string{"reviewer": {editor.MemberID}}
		}
		record, err := createRecordForTest(repo, ctx, admin, project.ID, input, "")
		must(t, err)
		return record
	}
	matching := issue("候选 已匹配", "open", "include", true, false)
	fixable := issue("候选 可调整", "open", "exclude", true, true)
	issue("候选 分类不符", "closed", "exclude", true, true)
	issue("候选 不可见", "open", "include", false, false)
	alreadyLinked := issue("候选 已关联", "open", "include", true, false)
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(admin), project.ID, store.CreateLinkInput{RelationID: relationID, SourceID: anchor.ID, TargetID: alreadyLinked.ID})
	must(t, err)
	for i := range 50 {
		issue(fmt.Sprintf("候选 不可修改 %d", i), "open", "exclude", true, false)
	}
	query := workitemfixture.RecordLinkCandidateQuery{ViewID: viewID, SourceID: sourceID, Search: "候选", Limit: 1}
	list := func(input workitemfixture.RecordLinkCandidateQuery) workitemfixture.RecordLinkCandidatePage {
		t.Helper()
		page, err := workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(editor), project.ID, anchor.ID, input)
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
	_, err = workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(editor), project.ID, anchor.ID, adjusted)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_search")
	adjusted.Search = query.Search
	first := list(adjusted)
	if !first.AdjustmentSearchAvailable || len(first.Items) != 0 || first.NextCursor == "" {
		t.Fatalf("a bounded empty page must retain its raw continuation: %+v", first)
	}
	query.Cursor = first.NextCursor
	_, err = workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(editor), project.ID, anchor.ID, query)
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
	conflict := list(workitemfixture.RecordLinkCandidateQuery{ViewID: "selector-conflict", SourceID: sourceID, Search: "已匹配", Adjustable: true})
	if len(conflict.Items) != 0 || conflict.NextCursor != "" {
		t.Fatalf("candidate search proposed clearing native relation classification: %+v", conflict)
	}
	contains := list(workitemfixture.RecordLinkCandidateQuery{ViewID: "text-contains", SourceID: sourceID, Search: "已匹配"})
	if contains.AdjustmentSearchAvailable || len(contains.Items) != 1 || contains.Items[0].ID != matching.ID {
		t.Fatalf("text containment falsely advertised adjustments or changed normal matching: %+v", contains)
	}
	unchanged, err := readWorkItemRecord(repo, ctx, editor, project.ID, fixable.ID)
	must(t, err)
	if unchanged.Revision != fixable.Revision || string(unchanged.Values["review"]) != `"exclude"` {
		t.Fatalf("candidate search wrote prospectively adjusted field values: %+v", unchanged)
	}
}

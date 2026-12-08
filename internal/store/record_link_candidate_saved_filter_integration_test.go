package store_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestLocalRelatedViewSavedFilterCandidatesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "候选使用已保存筛选")
	must(t, err)
	const viewID, formID, sourceID, primaryRelation, preferredRelation = "followups", "detail", "primary", "followup", "preferred-followup"
	view := store.ProjectDetailRelatedView{
		ID: viewID, Name: "跟踪", Collaborators: &store.ProjectRelatedViewCollaborators{AnyMember: true},
		Sources: []store.ProjectDetailRelatedViewSource{
			{ID: "preferred", Name: "优先来源", RelationID: preferredRelation, Direction: "outbound"},
			{ID: sourceID, Name: "可挂接来源", RelationID: primaryRelation, Direction: "outbound",
				Filter: &store.RecordQueryFilter{FieldID: "review", Operator: "eq", Value: json.RawMessage(`"include"`)}},
		},
		Columns: []store.ProjectRelatedViewColumn{{Kind: "title"}, {Kind: "field", ID: "decision", Name: "评审", FieldKind: "text",
			Mappings: []store.ProjectRelatedViewColumnMapping{
				{SourceID: "preferred", FieldID: "alternate-review"}, {SourceID: sourceID, FieldID: "review"},
			}}},
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, store.ProjectDefinition{Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", DetailFormID: formID},
			{ID: "issue", Key: "issue", Name: "缺陷", FieldBindings: []store.ProjectFieldBinding{{FieldID: "review"}, {FieldID: "alternate-review"}}},
		},
		Fields: []store.ProjectField{
			{ID: "review", Key: "review", Name: "评审", Kind: "text"},
			{ID: "alternate-review", Key: "alternate-review", Name: "优先评审", Kind: "text"},
		},
		Relations: []store.Relation{
			{ID: primaryRelation, Name: "跟踪", ReverseName: "需求", SourceTypeID: "request", TargetTypeID: "issue"},
			{ID: preferredRelation, Name: "优先跟踪", ReverseName: "需求", SourceTypeID: "request", TargetTypeID: "issue"},
		},
		Forms: []store.ProjectForm{{ID: formID, Key: formID, TypeID: "request", Name: "详情", Context: "detail",
			DetailLayout: &store.ProjectDetailLayout{Tabs: []store.ProjectDetailLayoutTab{{ID: "items", Name: "关联", RelatedViews: []store.ProjectDetailRelatedView{view}}}}}},
	})
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "候选评审", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	anchor, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "request", Title: "请求"}, "")
	must(t, err)
	issue := func(title, review, alternate string) store.Record {
		t.Helper()
		row, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "issue", Title: title,
			Values: map[string]json.RawMessage{
				"review": json.RawMessage(`"` + review + `"`), "alternate-review": json.RawMessage(`"` + alternate + `"`),
			},
		}, "")
		must(t, err)
		return row
	}
	old := issue("pick oldest", "include", "exclude")
	adjustable := issue("pick adjustable", "exclude", "exclude")
	newest := issue("pick newest", "include", "exclude")
	preferred := issue("pick rejected by prior edge", "include", "exclude")
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(admin), project.ID, store.CreateLinkInput{RelationID: preferredRelation, SourceID: anchor.ID, TargetID: preferred.ID})
	must(t, err)
	for i := range 50 {
		issue(fmt.Sprintf("padding %d", i), "include", "include")
	}
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	operations := &workitemfixture.RecordRelatedViewOperations{Filter: &store.RecordQueryFilter{All: []store.RecordQueryFilter{
		{FieldID: "decision", Operator: "eq", Value: json.RawMessage(`"include"`)},
		{FieldID: "title", Operator: "contains", Value: json.RawMessage(`"pick"`)},
	}}}
	settings, err := viewsServiceForTest(repo).PutRecordRelatedViewSettings(ctx, viewsActorForTest(editor), project.ID, anchor.ID, viewID, store.RecordRelatedViewSettingsInput{
		ExpectedConfigRevision: config.Revision, ExpectedFormID: formID, Operations: operations,
	})
	must(t, err)
	list := func(input workitemfixture.RecordLinkCandidateQuery) workitemfixture.RecordLinkCandidatePage {
		t.Helper()
		page, err := workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(editor), project.ID, anchor.ID, input)
		must(t, err)
		return page
	}
	counts := func() [2]int {
		t.Helper()
		var count [2]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM record_links WHERE (tenant_id,project_id)=($1,$2)),
			(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2))`, editor.TenantID, project.ID).Scan(&count[0], &count[1]))
		return count
	}
	before := counts()
	request := workitemfixture.RecordLinkCandidateQuery{ViewID: viewID, SourceID: sourceID, Limit: 1}
	empty := list(request)
	if len(empty.Items) != 0 || empty.NextCursor == "" {
		t.Fatalf("page of rejected raw candidates lost its continuation: %+v", empty)
	}
	request.Cursor = empty.NextCursor
	first := list(request)
	if len(first.Items) != 1 || first.Items[0].ID != newest.ID || first.NextCursor == "" {
		t.Fatalf("first candidate was not from the prospective selected edge: %+v", first)
	}
	request.Cursor = first.NextCursor
	last := list(request)
	if len(last.Items) != 1 || last.Items[0].ID != old.ID || last.NextCursor != "" {
		t.Fatalf("bounded window skipped a later candidate or failed to honor existing preferred source: %+v", last)
	}
	planned := list(workitemfixture.RecordLinkCandidateQuery{ViewID: viewID, SourceID: sourceID, Limit: 10, Search: "pick", Adjustable: true})
	var ids []string
	for _, candidate := range planned.Items {
		ids = append(ids, candidate.ID)
		if candidate.RequiresAdjustment != (candidate.ID == adjustable.ID) {
			t.Fatalf("wrong prospective adjustment classification: %+v", candidate)
		}
	}
	if !slices.Equal(ids, []string{newest.ID, adjustable.ID, old.ID}) || planned.NextCursor != "" || !planned.AdjustmentSearchAvailable {
		t.Fatalf("saved filtering ignored the planned source patch or first readable column: %+v", planned)
	}
	after, err := readWorkItemRecord(repo, ctx, editor, project.ID, adjustable.ID)
	must(t, err)
	if got := counts(); got != before || after.Revision != adjustable.Revision || string(after.Values["review"]) != `"exclude"` {
		t.Fatalf("candidate selection changed persistent state: %+v, before=%v after=%v", after, before, got)
	}
	_, err = viewsServiceForTest(repo).PutRecordRelatedViewSettings(ctx, viewsActorForTest(editor), project.ID, anchor.ID, viewID, store.RecordRelatedViewSettingsInput{
		ExpectedConfigRevision: config.Revision, ExpectedFormID: formID, ExpectedRevision: settings.Revision, ResetToDefaults: true,
	})
	must(t, err)
	_, err = workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(editor), project.ID, anchor.ID, request)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
}

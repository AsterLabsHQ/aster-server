package server_test

import (
	"encoding/json"
	"fmt"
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

func TestLocalRelatedViewSavedFilterCandidatesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "候选使用已保存筛选")
	must(t, err)
	const viewID, formID, sourceID, primaryRelation, preferredRelation = "followups", "detail", "primary", "followup", "preferred-followup"
	view := configmodel.ProjectDetailRelatedView{
		ID: viewID, Name: "跟踪", Collaborators: &configmodel.ProjectRelatedViewCollaborators{AnyMember: true},
		Sources: []configmodel.ProjectDetailRelatedViewSource{
			{ID: "preferred", Name: "优先来源", RelationID: preferredRelation, Direction: "outbound"},
			{ID: sourceID, Name: "可挂接来源", RelationID: primaryRelation, Direction: "outbound",
				Filter: &viewsmodel.RecordQueryFilter{FieldID: "review", Operator: "eq", Value: json.RawMessage(`"include"`)}},
		},
		Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}, {Kind: "field", ID: "decision", Name: "评审", FieldKind: "text",
			Mappings: []configmodel.ProjectRelatedViewColumnMapping{
				{SourceID: "preferred", FieldID: "alternate-review"}, {SourceID: sourceID, FieldID: "review"},
			}}},
	}
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", DetailFormID: formID},
			{ID: "issue", Key: "issue", Name: "缺陷", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "review"}, {FieldID: "alternate-review"}}},
		},
		Fields: []configmodel.ProjectField{
			{ID: "review", Key: "review", Name: "评审", Kind: "text"},
			{ID: "alternate-review", Key: "alternate-review", Name: "优先评审", Kind: "text"},
		},
		Relations: []configmodel.Relation{
			{ID: primaryRelation, Name: "跟踪", ReverseName: "需求", SourceTypeID: "request", TargetTypeID: "issue"},
			{ID: preferredRelation, Name: "优先跟踪", ReverseName: "需求", SourceTypeID: "request", TargetTypeID: "issue"},
		},
		Forms: []configmodel.ProjectForm{{ID: formID, Key: formID, TypeID: "request", Name: "详情", Context: "detail",
			DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "items", Name: "关联", RelatedViews: []configmodel.ProjectDetailRelatedView{view}}}}}},
	})
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "候选评审", SpaceID: space.ID}, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	anchor, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "request", Title: "请求"}, "")
	must(t, err)
	issue := func(title, review, alternate string) workitemmodel.Record {
		t.Helper()
		row, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: title,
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
	_, err = repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateLinkInput{RelationID: preferredRelation, SourceID: anchor.ID, TargetID: preferred.ID})
	must(t, err)
	for i := range 50 {
		issue(fmt.Sprintf("padding %d", i), "include", "include")
	}
	config, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	operations := &workitemfixture.RecordRelatedViewOperations{Filter: &viewsmodel.RecordQueryFilter{All: []viewsmodel.RecordQueryFilter{
		{FieldID: "decision", Operator: "eq", Value: json.RawMessage(`"include"`)},
		{FieldID: "title", Operator: "contains", Value: json.RawMessage(`"pick"`)},
	}}}
	settings, err := repo.Views.PutRecordRelatedViewSettings(ctx, viewFixtureActor(t, editor), project.ID, anchor.ID, viewID, viewsmodel.RecordRelatedViewSettingsInput{
		ExpectedConfigRevision: config.Revision, ExpectedFormID: formID, Operations: operations,
	})
	must(t, err)
	list := func(input workitemfixture.RecordLinkCandidateQuery) workitemfixture.RecordLinkCandidatePage {
		t.Helper()
		page, err := repo.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, input)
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
	after, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, adjustable.ID)
	must(t, err)
	if got := counts(); got != before || after.Revision != adjustable.Revision || string(after.Values["review"]) != `"exclude"` {
		t.Fatalf("candidate selection changed persistent state: %+v, before=%v after=%v", after, before, got)
	}
	_, err = repo.Views.PutRecordRelatedViewSettings(ctx, viewFixtureActor(t, editor), project.ID, anchor.ID, viewID, viewsmodel.RecordRelatedViewSettingsInput{
		ExpectedConfigRevision: config.Revision, ExpectedFormID: formID, ExpectedRevision: settings.Revision, ResetToDefaults: true,
	})
	must(t, err)
	_, err = repo.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, request)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
}

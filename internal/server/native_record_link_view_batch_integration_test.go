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

func TestBatchRecordLinksFromViewOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "批量关联视图")
	must(t, err)
	const formID, viewID, sourceID, relationID = "request-detail", "issues", "primary", "followup"
	const limitedSourceID, limitedRelationID = "limited", "limited-followup"
	sourceLimit := 2
	filter := &viewsmodel.RecordQueryFilter{FieldID: "review", Operator: "eq", Value: json.RawMessage(`"include"`)}
	definitions := configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", DetailFormID: formID},
			{ID: "issue", Key: "issue", Name: "缺陷", Visibility: "participants", RoleIDs: []string{"reviewer"},
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "review", ReadRoleIDs: []string{"reviewer"}}}},
		},
		Roles:  []configmodel.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "评审者"}},
		Fields: []configmodel.ProjectField{{ID: "review", Key: "review", Name: "评审", Kind: "text"}},
		Relations: []configmodel.Relation{
			{ID: relationID, Name: "待跟踪", ReverseName: "需求", SourceTypeID: "request", TargetTypeID: "issue"},
			{ID: limitedRelationID, Name: "限额跟踪", ReverseName: "需求", SourceTypeID: "request", TargetTypeID: "issue", SourceMax: &sourceLimit},
		},
		Forms: []configmodel.ProjectForm{{ID: formID, Key: formID, Name: "需求详情", Context: "detail", TypeID: "request",
			DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "related", Name: "关联", RelatedViews: []configmodel.ProjectDetailRelatedView{{
				ID: viewID, Name: "待跟踪", Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}},
				Sources: []configmodel.ProjectDetailRelatedViewSource{
					{ID: sourceID, Name: "本项目缺陷", RelationID: relationID, Direction: "outbound", Filter: filter},
					{ID: limitedSourceID, Name: "限额缺陷", RelationID: limitedRelationID, Direction: "outbound", Filter: filter},
				},
			}}}}},
		}},
	}
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, definitions)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "批量关联项目", SpaceID: space.ID}, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	anchor, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "request", Title: "评审需求"}, "")
	must(t, err)
	issue := func(title, decision string, visible, reviewer bool) string {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: title, Values: map[string]json.RawMessage{
			"review": json.RawMessage(`"` + decision + `"`),
		}}
		if visible {
			input.AssigneeIDs = []string{editor.MemberID}
		}
		if reviewer {
			input.RoleAssignments = map[string][]string{"reviewer": {editor.MemberID}}
		}
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, input, "")
		must(t, err)
		return record.ID
	}
	first := issue("候选甲", "include", true, true)
	second := issue("候选乙", "include", true, true)
	third := issue("候选丙", "include", true, true)
	filtered := issue("筛选不符", "exclude", true, true)
	unreadable := issue("筛选字段受限", "include", true, false)
	hidden := issue("工作项不可见", "include", false, false)
	config, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	guard := workitemfixture.RecordLinkViewAttachGuard{ViewID: viewID, SourceID: sourceID, ExpectedConfigRevision: config.Revision,
		ExpectedFormID: formID, ExpectedAnchorRevision: currentWorkItemRevision(t, repo, editor, project.ID, anchor.ID)}
	assertCounts := func(want int) {
		t.Helper()
		var links, events int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM record_links WHERE (tenant_id, project_id) = ($1,$2)),
			(SELECT count(*) FROM event_outbox WHERE (tenant_id, project_id) = ($1,$2) AND event_type = 'work_item.linked')`,
			admin.TenantID, project.ID).Scan(&links, &events))
		if links != want || events != want {
			t.Fatalf("expected %d links and events, got %d links and %d events", want, links, events)
		}
	}
	writes := func(actor testworld.Actor, guard workitemfixture.RecordLinkViewAttachGuard, ids ...string) ([]workitemmodel.Link, error) {
		return repo.WorkItems.BatchCreateRecordLinksFromView(ctx, workItemActorForAPITest(t, actor), project.ID, anchor.ID, guard, ids)
	}
	for _, failure := range []struct {
		name, code string
		actor      testworld.Actor
		ids        []string
		status     int
	}{
		{"empty selection", "invalid_record_link_view", editor, nil, http.StatusBadRequest},
		{"duplicate", "invalid_record_link_view", editor, []string{first, first}, http.StatusBadRequest},
		{"anchor as target", "invalid_record_link_view", editor, []string{first, anchor.ID}, http.StatusBadRequest},
		{"read-only role", "project_read_only", viewer, []string{first, second}, http.StatusForbidden},
		{"unreadable record", "record_not_found", editor, []string{first, hidden}, http.StatusNotFound},
		{"unreadable field", "record_link_view_filter_mismatch", editor, []string{first, unreadable}, http.StatusConflict},
		{"mismatched filter", "record_link_view_filter_mismatch", editor, []string{first, filtered}, http.StatusConflict},
	} {
		t.Run(failure.name, func(t *testing.T) {
			links, err := writes(failure.actor, guard, failure.ids...)
			requireDomainError(t, err, failure.status, failure.code)
			if len(links) != 0 {
				t.Fatalf("failed batch returned partial results: %+v", links)
			}
			assertCounts(0)
		})
	}
	limitedGuard := guard
	limitedGuard.SourceID = limitedSourceID
	_, err = writes(editor, limitedGuard, first)
	requireDomainError(t, err, http.StatusForbidden, "record_link_capacity_forbidden")
	adminLimitedGuard := limitedGuard
	adminLimitedGuard.ExpectedAnchorRevision = currentWorkItemRevision(t, repo, admin, project.ID, anchor.ID)
	_, err = writes(admin, adminLimitedGuard, first, second, third)
	requireDomainError(t, err, http.StatusConflict, "relation_limit")
	assertCounts(0)

	stale := guard
	stale.ExpectedAnchorRevision = currentWorkItemRevision(t, repo, admin, project.ID, anchor.ID)
	_, err = writes(editor, stale, first, second)
	requireDomainError(t, err, http.StatusConflict, "stale_record_link_view")
	stale = guard
	stale.ExpectedConfigRevision++
	_, err = writes(editor, stale, first, second)
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")
	assertCounts(0)

	want := []workitemmodel.Link{
		{RelationID: relationID, SourceID: anchor.ID, TargetID: second},
		{RelationID: relationID, SourceID: anchor.ID, TargetID: first},
	}
	for range 2 {
		links, err := writes(editor, guard, second, first)
		must(t, err)
		if !slices.Equal(links, want) {
			t.Fatalf("expected ordered links %v, got %v", want, links)
		}
		assertCounts(2)
	}

	t.Run("explicit field adjustment preview and confirmation", func(t *testing.T) {
		adjustedAnchor, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "request", Title: "明确确认字段调整"}, "")
		must(t, err)
		guard.ExpectedAnchorRevision = currentWorkItemRevision(t, repo, editor, project.ID, adjustedAnchor.ID)
		selection := []string{filtered, third}
		read := func(id string) workitemmodel.Record {
			t.Helper()
			record, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, id)
			must(t, err)
			return record
		}
		updatedEvents := func(want int) {
			t.Helper()
			var count int
			must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE (tenant_id, project_id) = ($1,$2)
				AND event_type = 'work_item.updated'`, admin.TenantID, project.ID).Scan(&count))
			if count != want {
				t.Fatalf("expected %d update events, got %d", want, count)
			}
		}
		assertUnchanged := func(prior workitemmodel.Record) {
			t.Helper()
			if got := read(prior.ID); got.Revision != prior.Revision || string(got.Values["review"]) != string(prior.Values["review"]) {
				t.Fatalf("preview or stale confirmation changed a target: got %+v, prior %+v", got, prior)
			}
			assertCounts(2)
		}
		previewSelection := func(ids []string) (workitemfixture.RelatedViewAttachPreview, error) {
			return repo.WorkItems.PreviewLocalRelatedViewAttach(ctx, workItemActorForAPITest(t, editor), project.ID, adjustedAnchor.ID, guard, ids)
		}
		confirmSelection := func(ids []string, previewHash string) ([]workitemmodel.Link, error) {
			return repo.WorkItems.ConfirmLocalRelatedViewAttach(ctx, workItemActorForAPITest(t, editor), project.ID, adjustedAnchor.ID, guard, ids, previewHash)
		}
		before, alreadyMatches := read(filtered), read(third)
		_, err = repo.WorkItems.BatchCreateRecordLinksFromView(ctx, workItemActorForAPITest(t, editor), project.ID, adjustedAnchor.ID, guard, selection)
		requireDomainError(t, err, http.StatusConflict, "record_link_view_filter_mismatch")
		_, err = previewSelection([]string{filtered, unreadable})
		requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
		limitedGuard.ExpectedAnchorRevision = guard.ExpectedAnchorRevision
		_, err = repo.WorkItems.PreviewLocalRelatedViewAttach(ctx, workItemActorForAPITest(t, editor), project.ID, adjustedAnchor.ID, limitedGuard, selection)
		requireDomainError(t, err, http.StatusForbidden, "record_link_capacity_forbidden")
		adminLimitedGuard.ExpectedAnchorRevision = currentWorkItemRevision(t, repo, admin, project.ID, adjustedAnchor.ID)
		_, err = repo.WorkItems.PreviewLocalRelatedViewAttach(ctx, workItemActorForAPITest(t, admin), project.ID, adjustedAnchor.ID, adminLimitedGuard, []string{filtered, third, second})
		requireDomainError(t, err, http.StatusConflict, "relation_limit")
		assertUnchanged(before)
		updatedEvents(0)

		preview, err := previewSelection(selection)
		must(t, err)
		if len(preview.PreviewHash) != 64 || len(preview.Items) != 2 || preview.Items[0].RecordID != filtered ||
			preview.Items[0].Revision != string(before.WorkItemRevision) || len(preview.Items[0].Changes) != 1 || preview.Items[1].RecordID != third || len(preview.Items[1].Changes) != 0 {
			t.Fatalf("unexpected attach adjustment plan: %+v", preview)
		}
		assertUnchanged(before)
		updatedEvents(0)
		change := preview.Items[0].Changes[0]
		if change.FieldID != "review" || string(change.Before) != `"exclude"` || string(change.After) != `"include"` {
			t.Fatalf("preview showed unexpected field values: %+v", change)
		}
		_, err = confirmSelection([]string{third, filtered}, preview.PreviewHash)
		requireDomainError(t, err, http.StatusConflict, "stale_related_view_attach_preview")
		assertUnchanged(before)
		updatedEvents(0)
		title := "预览后改名"
		newer, err := updateAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, filtered, workitemtx.UpdateRecordTxInput{Revision: before.Revision, Title: &title})
		must(t, err)
		_, err = confirmSelection(selection, preview.PreviewHash)
		requireDomainError(t, err, http.StatusConflict, "stale_related_view_attach_preview")
		assertUnchanged(newer)
		updatedEvents(1)

		preview, err = previewSelection(selection)
		must(t, err)
		links, err := confirmSelection(selection, preview.PreviewHash)
		must(t, err)
		want := []workitemmodel.Link{
			{RelationID: relationID, SourceID: adjustedAnchor.ID, TargetID: filtered},
			{RelationID: relationID, SourceID: adjustedAnchor.ID, TargetID: third},
		}
		if !slices.Equal(links, want) {
			t.Fatalf("expected %v, got %v", want, links)
		}
		if got := read(filtered); got.Revision != newer.Revision+1 || string(got.Values["review"]) != `"include"` {
			t.Fatalf("confirmed target did not get its planned filter value: %+v", got)
		}
		if got := read(third); got.Revision != alreadyMatches.Revision {
			t.Fatalf("matching target was unnecessarily updated: %+v", got)
		}
		assertCounts(4)
		updatedEvents(2)
	})
}

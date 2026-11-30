package store_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestPlanDraftDeliverablesOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.New(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.CreateSpace(ctx, admin, "交付物共享草稿")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "artifact", Key: "artifact", Name: "交付件"})
	config.Fields = append(config.Fields, store.ProjectField{ID: "review-note", Key: "review_note", Name: "审阅说明", Kind: "text"})
	config.Types[0].FieldBindings = append(config.Types[0].FieldBindings, store.ProjectFieldBinding{FieldID: "review-note"})
	one := 1
	config.Relations = append(config.Relations, store.Relation{ID: "artifact-link", Name: "关联交付件", ReverseName: "来源工作项",
		SourceTypeID: "delivery", TargetTypeID: "artifact", SourceMax: &one, TargetMax: &one})
	port := store.ProjectPlanDeliverableRelation{RelationID: "artifact-link", Direction: "outbound"}
	flow := config.Workflows[0].NodeFlow
	flow.PlanDraftPermissions = &store.ProjectPlanDraftPermissions{EditRoleIDs: []string{"developer"}, PublishRoleIDs: []string{"lead"}}
	flow.Nodes[0].PlanDeliverables = &store.ProjectPlanDeliverables{FieldIDs: []string{"evidence", "review-note"}, Relations: []store.ProjectPlanDeliverableRelation{port}}
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "交付物项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = repo.SetProjectMember(ctx, admin, project.ID, editor.MemberID, "editor")
	must(t, err)
	root, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "编辑中的交付工作项",
		RoleAssignments: map[string][]string{"developer": {editor.MemberID}}, Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"旧版本"`)}}, "")
	must(t, err)
	createArtifact := func(title string) store.Record {
		t.Helper()
		item, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "artifact", Title: title}, "")
		must(t, err)
		return item
	}
	current, replacement, stagedTarget := createArtifact("原始交付件"), createArtifact("替代交付件"), createArtifact("待归档交付件")
	old := store.Link{SourceID: root.ID, TargetID: current.ID, RelationID: port.RelationID}
	newLink := store.Link{SourceID: root.ID, TargetID: replacement.ID, RelationID: port.RelationID}
	_, err = repo.CreateLink(ctx, admin, project.ID, old)
	must(t, err)
	_, err = repo.UpdateRecord(ctx, editor, project.ID, root.ID, store.UpdateRecordInput{Revision: root.Revision,
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"绕过草稿"`)}})
	requireStatus(t, err, http.StatusForbidden)
	requireStatus(t, repo.DeleteLink(ctx, editor, project.ID, old), http.StatusForbidden)
	_, err = repo.CreateLink(ctx, editor, project.ID, newLink)
	requireStatus(t, err, http.StatusForbidden)
	publishable, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "编辑者可发布的工作项",
		RoleAssignments: map[string][]string{"lead": {editor.MemberID}}}, "")
	must(t, err)
	projectConfig, err := repo.Config(ctx, admin, project.ID)
	must(t, err)
	checkReplacement := func(previous, next string) {
		t.Helper()
		input := store.ReplaceLinkInput{Direction: "inbound", AnchorID: current.ID, PreviousID: previous, ReplacementID: next,
			ExpectedConfigRevision: projectConfig.Revision}
		key := "protected-plan-deliverable-" + next
		_, err := repo.ReplaceLink(ctx, editor, project.ID, port.RelationID, input, key)
		requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
		assertReplacementLinks(t, repo, admin, project.ID, current.ID, "inbound", store.Link{RelationID: port.RelationID, SourceID: previous, TargetID: current.ID})
		link, err := repo.ReplaceLink(ctx, admin, project.ID, port.RelationID, input, key)
		must(t, err)
		assertReplacementLinks(t, repo, admin, project.ID, current.ID, "inbound", link)
	}
	checkReplacement(root.ID, publishable.ID)
	checkReplacement(publishable.ID, root.ID)

	rowID := "node:" + root.ID + ":intake"
	plan, err := repo.RecordPlan(ctx, editor, project.ID, root.ID)
	must(t, err)
	var options *store.RecordPlanDeliverableOptions
	for _, row := range plan.Rows {
		if row.ID == rowID {
			options = row.PlanDeliverables
		}
	}
	if options == nil || len(options.Fields) != 2 || len(options.Relations) != 1 || len(options.Relations[0].Targets) != 1 || options.Relations[0].Targets[0].ID != current.ID || !options.Relations[0].CanEdit {
		t.Fatalf("unexpected deliverable affordance: %+v", options)
	}
	stage := func(actor store.Principal, revision int64, value store.RecordPlanDraftDeliverables) store.RecordPlanDraft {
		t.Helper()
		result, err := repo.SaveRecordPlanDraft(ctx, actor, project.ID, root.ID, store.SaveRecordPlanDraftInput{Revision: revision,
			Changes: []store.RecordPlanDraftEdit{{RowID: rowID, Deliverables: &value}}})
		must(t, err)
		return result
	}
	draft := stage(editor, 0, store.RecordPlanDraftDeliverables{Fields: map[string]json.RawMessage{"evidence": json.RawMessage(`null`)}})
	draft = stage(admin, draft.Revision, store.RecordPlanDraftDeliverables{
		Fields: map[string]json.RawMessage{"review-note": json.RawMessage(`"可交付"`)}, Links: []store.RecordPlanDraftDeliverableLink{{ProjectPlanDeliverableRelation: port, TargetIDs: []string{replacement.ID}}},
	})
	if len(draft.Changes) != 1 || len(draft.Changes[0].Deliverables.Fields) != 2 {
		t.Fatalf("draft did not merge independent fields: %+v", draft)
	}
	before, err := repo.Record(ctx, admin, project.ID, root.ID)
	must(t, err)
	if string(before.Values["evidence"]) != `"旧版本"` || len(before.Values["review-note"]) != 0 {
		t.Fatalf("staging touched online fields: %+v", before.Values)
	}
	request := store.PreviewRecordPlanDraftInput{Revision: draft.Revision}
	preview, err := repo.PreviewRecordPlanDraft(ctx, admin, project.ID, root.ID, request)
	must(t, err)
	result, err := repo.PublishRecordPlanDraft(ctx, admin, project.ID, root.ID, store.PublishRecordPlanDraftInput{PreviewRecordPlanDraftInput: request, PreviewHash: preview.PreviewHash})
	must(t, err)
	after, err := repo.Record(ctx, admin, project.ID, root.ID)
	must(t, err)
	if len(after.Values["evidence"]) != 0 || string(after.Values["review-note"]) != `"可交付"` {
		t.Fatalf("publish did not apply the authored changes: %+v", after.Values)
	}
	links, err := repo.ListRecordLinks(ctx, admin, project.ID, root.ID, store.RecordLinkQueryInput{RelationID: port.RelationID, Direction: port.Direction})
	must(t, err)
	if len(links.Items) != 1 || links.Items[0].Record.ID != replacement.ID {
		t.Fatalf("cardinality-limited replacement did not update the relationship: %+v", links.Items)
	}
	staged := stage(editor, result.Revision, store.RecordPlanDraftDeliverables{Links: []store.RecordPlanDraftDeliverableLink{{ProjectPlanDeliverableRelation: port, TargetIDs: []string{stagedTarget.ID}}}})
	_, err = repo.SetRecordArchived(ctx, admin, project.ID, stagedTarget.ID, stagedTarget.Revision, true)
	must(t, err)
	hidden, err := repo.RecordPlanDraft(ctx, editor, project.ID, root.ID)
	must(t, err)
	if !hidden.ChangesUnavailable || hidden.CanReset || len(hidden.Changes) != 0 || hidden.Revision != staged.Revision {
		t.Fatalf("archived staged relation target must not leak through draft GET: %+v", hidden)
	}
}

func TestPlanDraftDeliverablesReplaceVisibilityGrantOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.New(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	publisher := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.CreateSpace(ctx, admin, "交付物关联授权")
	must(t, err)
	config := nodeFlowConfiguration()
	const relationID, readyRelationID, fieldID = "source-deliverable", "ready-deliverable", "delivery-class"
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "source", Key: "source", Name: "交付来源", RoleIDs: []string{"lead"}})
	config.Types[0].FieldBindings = append(config.Types[0].FieldBindings, store.ProjectFieldBinding{FieldID: fieldID})
	config.Types[0].VisibilityRules = []store.WorkItemVisibilityRule{{ID: "source-lead", Name: "仅交付来源负责人", Match: "always",
		RelatedParticipants: []store.WorkItemRelatedParticipant{
			{RelationID: relationID, Direction: "reverse", RoleIDs: []string{"lead"}},
			{RelationID: readyRelationID, Direction: "reverse", RoleIDs: []string{"lead"}},
		}}}
	config.Fields = append(config.Fields, store.ProjectField{ID: fieldID, Key: fieldID, Name: "交付分类", Kind: "select",
		Options: []store.Option{{ID: "ready", Label: "可交付"}, {ID: "draft", Label: "待确认"}}})
	one := 1
	config.Relations = []store.Relation{
		{ID: relationID, Name: "待确认交付工作项", ReverseName: "待确认交付来源", SourceTypeID: "source",
			TargetTypeID: "delivery", TargetMax: &one, TargetFieldID: fieldID, TargetOptionID: "draft"},
		{ID: readyRelationID, Name: "可交付工作项", ReverseName: "已确认交付来源", SourceTypeID: "source",
			TargetTypeID: "delivery", TargetMax: &one, TargetFieldID: fieldID, TargetOptionID: "ready"},
	}
	port := store.ProjectPlanDeliverableRelation{RelationID: relationID, Direction: "inbound"}
	readyPort := store.ProjectPlanDeliverableRelation{RelationID: readyRelationID, Direction: "inbound"}
	flow := config.Workflows[0].NodeFlow
	flow.PlanDraftPermissions = &store.ProjectPlanDraftPermissions{PublishRoleIDs: []string{"lead"}}
	flow.Nodes[0].PlanDeliverables = &store.ProjectPlanDeliverables{FieldIDs: []string{fieldID, "evidence"}, Relations: []store.ProjectPlanDeliverableRelation{port, readyPort}}
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "交付关联权限项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = repo.SetProjectMember(ctx, admin, project.ID, publisher.MemberID, "editor")
	must(t, err)
	assignments := map[string][]string{"lead": {publisher.MemberID}}
	first, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "source", Title: "原交付来源", RoleAssignments: assignments}, "")
	must(t, err)
	next, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "source", Title: "新交付来源", RoleAssignments: assignments}, "")
	must(t, err)
	root, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "关联授权的交付项", RoleAssignments: assignments,
		Values: map[string]json.RawMessage{fieldID: json.RawMessage(`"draft"`)}}, "")
	must(t, err)
	_, err = repo.Record(ctx, publisher, project.ID, root.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	storeReplacementTestLink(t, repo, admin, project.ID, relationID, first.ID, root.ID)
	stageAndPreview := func(revision int64, value *store.RecordPlanDraftDeliverables) store.PublishRecordPlanDraftInput {
		t.Helper()
		staged, err := repo.SaveRecordPlanDraft(ctx, publisher, project.ID, root.ID, store.SaveRecordPlanDraftInput{Revision: revision,
			Changes: []store.RecordPlanDraftEdit{{RowID: "node:" + root.ID + ":intake", Deliverables: value}},
		})
		must(t, err)
		request := store.PreviewRecordPlanDraftInput{Revision: staged.Revision}
		preview, err := repo.PreviewRecordPlanDraft(ctx, publisher, project.ID, root.ID, request)
		must(t, err)
		return store.PublishRecordPlanDraftInput{PreviewRecordPlanDraftInput: request, PreviewHash: preview.PreviewHash}
	}
	publish := func(revision int64, value *store.RecordPlanDraftDeliverables) int64 {
		t.Helper()
		request := stageAndPreview(revision, value)
		published, err := repo.PublishRecordPlanDraft(ctx, publisher, project.ID, root.ID, request)
		must(t, err)
		return published.Revision
	}
	revision := publish(0, &store.RecordPlanDraftDeliverables{
		Links: []store.RecordPlanDraftDeliverableLink{{ProjectPlanDeliverableRelation: port, TargetIDs: []string{next.ID}}},
	})
	assertReplacementLinks(t, repo, publisher, project.ID, root.ID, "inbound", store.Link{RelationID: relationID, SourceID: next.ID, TargetID: root.ID})
	before, err := repo.Record(ctx, publisher, project.ID, root.ID)
	must(t, err)
	ready := map[string]json.RawMessage{fieldID: json.RawMessage(`"ready"`)}
	_, err = repo.UpdateRecord(ctx, publisher, project.ID, root.ID, store.UpdateRecordInput{Revision: before.Revision, Values: ready})
	requireDomainError(t, err, http.StatusConflict, "relation_filter_conflict")
	revision = publish(revision, &store.RecordPlanDraftDeliverables{Fields: ready, Links: []store.RecordPlanDraftDeliverableLink{
		{ProjectPlanDeliverableRelation: port, TargetIDs: []string{}},
		{ProjectPlanDeliverableRelation: readyPort, TargetIDs: []string{first.ID}},
	}})
	after, err := repo.Record(ctx, publisher, project.ID, root.ID)
	must(t, err)
	if string(after.Values[fieldID]) != `"ready"` {
		t.Fatalf("published selector field = %s, want ready", after.Values[fieldID])
	}
	readyLink := store.Link{RelationID: readyRelationID, SourceID: first.ID, TargetID: root.ID}
	assertReplacementLinks(t, repo, publisher, project.ID, root.ID, "inbound", readyLink)
	stranger, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "source", Title: "未授权交付来源"}, "")
	must(t, err)
	unavailable := stageAndPreview(revision, &store.RecordPlanDraftDeliverables{
		Fields: map[string]json.RawMessage{"evidence": json.RawMessage(`"不可写入"`)},
		Links:  []store.RecordPlanDraftDeliverableLink{{ProjectPlanDeliverableRelation: readyPort, TargetIDs: []string{stranger.ID}}},
	})
	_, err = repo.PublishRecordPlanDraft(ctx, publisher, project.ID, root.ID, unavailable)
	requireDomainError(t, err, http.StatusForbidden, "record_visibility_rule_forbidden")
	assertReplacementLinks(t, repo, publisher, project.ID, root.ID, "inbound", readyLink)
	rolledBack, err := repo.Record(ctx, publisher, project.ID, root.ID)
	must(t, err)
	if len(rolledBack.Values["evidence"]) != 0 {
		t.Fatalf("failed publish persisted a field: %+v", rolledBack.Values)
	}
}

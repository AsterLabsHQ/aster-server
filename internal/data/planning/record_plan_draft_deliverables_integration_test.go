package planning_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestPlanDraftDeliverablesOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "交付物共享草稿")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "artifact", Key: "artifact", Name: "交付件"})
	config.Fields = append(config.Fields, configmodel.ProjectField{ID: "review-note", Key: "review_note", Name: "审阅说明", Kind: "text"})
	config.Types[0].FieldBindings = append(config.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "review-note"})
	one := 1
	config.Relations = append(config.Relations, configmodel.Relation{ID: "artifact-link", Name: "关联交付件", ReverseName: "来源工作项",
		SourceTypeID: "delivery", TargetTypeID: "artifact", SourceMax: &one, TargetMax: &one})
	port := configmodel.ProjectPlanDeliverableRelation{RelationID: "artifact-link", Direction: "outbound"}
	flow := config.Workflows[0].NodeFlow
	flow.PlanDraftPermissions = &configmodel.ProjectPlanDraftPermissions{EditRoleIDs: []string{"developer"}, PublishRoleIDs: []string{"lead"}}
	flow.Nodes[0].PlanDeliverables = &configmodel.ProjectPlanDeliverables{FieldIDs: []string{"evidence", "review-note"}, Relations: []configmodel.ProjectPlanDeliverableRelation{port}}
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "交付物项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "编辑中的交付工作项",
		RoleAssignments: map[string][]string{"developer": {editor.MemberID}}, Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"旧版本"`)}}, "")
	must(t, err)
	createArtifact := func(title string) workitemmodel.Record {
		t.Helper()
		item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "artifact", Title: title}, "")
		must(t, err)
		return item
	}
	current, replacement, stagedTarget := createArtifact("原始交付件"), createArtifact("替代交付件"), createArtifact("待归档交付件")
	old := workitemmodel.Link{SourceID: root.ID, TargetID: current.ID, RelationID: port.RelationID}
	newLink := workitemmodel.Link{SourceID: root.ID, TargetID: replacement.ID, RelationID: port.RelationID}
	_, err = repo.WorkItems.CreateLink(ctx, workItemActor(admin), project.ID, old)
	must(t, err)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, root.ID, workitemtx.UpdateRecordTxInput{Revision: root.Revision,
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"绕过草稿"`)}})
	requireStatus(t, err, http.StatusForbidden)
	requireStatus(t, repo.WorkItems.DeleteLink(ctx, workItemActor(editor), project.ID, old), http.StatusForbidden)
	_, err = repo.WorkItems.CreateLink(ctx, workItemActor(editor), project.ID, newLink)
	requireStatus(t, err, http.StatusForbidden)
	publishable, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "编辑者可发布的工作项",
		RoleAssignments: map[string][]string{"lead": {editor.MemberID}}}, "")
	must(t, err)
	projectConfig, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	checkReplacement := func(previous, next string) {
		t.Helper()
		input := workitemfixture.ReplaceLinkInput{Direction: "inbound", AnchorID: current.ID, PreviousID: previous, ReplacementID: next,
			ExpectedConfigRevision: projectConfig.Revision}
		key := "protected-plan-deliverable-" + next
		_, err := repo.WorkItems.ReplaceLink(ctx, workItemActor(editor), project.ID, port.RelationID, input, key)
		requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
		assertReplacementLinks(t, repo, admin, project.ID, current.ID, "inbound", workitemmodel.Link{RelationID: port.RelationID, SourceID: previous, TargetID: current.ID})
		link, err := repo.WorkItems.ReplaceLink(ctx, workItemActor(admin), project.ID, port.RelationID, input, key)
		must(t, err)
		assertReplacementLinks(t, repo, admin, project.ID, current.ID, "inbound", link)
	}
	checkReplacement(root.ID, publishable.ID)
	checkReplacement(publishable.ID, root.ID)

	rowID := "node:" + root.ID + ":intake"
	plan, err := repo.Planning.RecordPlan(ctx, planningActor(editor), project.ID, root.ID)
	must(t, err)
	var options *planningbiz.RecordPlanDeliverableOptions
	for _, row := range plan.Rows {
		if row.ID == rowID {
			options = row.PlanDeliverables
		}
	}
	if options == nil || len(options.Fields) != 2 || len(options.Relations) != 1 || len(options.Relations[0].Targets) != 1 || options.Relations[0].Targets[0].ID != current.ID || !options.Relations[0].CanEdit {
		t.Fatalf("unexpected deliverable affordance: %+v", options)
	}
	getDraft := func(actor testworld.Actor) planningbiz.RecordPlanDraft {
		t.Helper()
		draft, err := repo.Planning.RecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID)
		must(t, err)
		return draft
	}
	stage := func(actor testworld.Actor, value planningbiz.RecordPlanDraftDeliverables) planningbiz.RecordPlanDraft {
		t.Helper()
		result, err := repo.Planning.SaveRecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID, planningbiz.SaveRecordPlanDraftInput{Revision: getDraft(actor).Revision,
			Changes: []planningbiz.RecordPlanDraftEdit{{RowID: rowID, Deliverables: &value}}})
		must(t, err)
		return result
	}
	stage(editor, planningbiz.RecordPlanDraftDeliverables{Fields: map[string]json.RawMessage{"evidence": json.RawMessage(`null`)}})
	draft := stage(admin, planningbiz.RecordPlanDraftDeliverables{
		Fields: map[string]json.RawMessage{"review-note": json.RawMessage(`"可交付"`)}, Links: []planningbiz.RecordPlanDraftDeliverableLink{{ProjectPlanDeliverableRelation: port, TargetIDs: []string{replacement.ID}}},
	})
	if len(draft.Changes) != 1 || len(draft.Changes[0].Deliverables.Fields) != 2 {
		t.Fatalf("draft did not merge independent fields: %+v", draft)
	}
	before, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, root.ID)
	must(t, err)
	if string(before.Values["evidence"]) != `"旧版本"` || len(before.Values["review-note"]) != 0 {
		t.Fatalf("staging touched online fields: %+v", before.Values)
	}
	request := planningbiz.PreviewRecordPlanDraftInput{Revision: draft.Revision}
	preview, err := repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(admin), project.ID, root.ID, request)
	must(t, err)
	_, err = repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(admin), project.ID, root.ID, planningbiz.PublishRecordPlanDraftInput{PreviewRecordPlanDraftInput: request, PreviewHash: preview.PreviewHash})
	must(t, err)
	after, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, root.ID)
	must(t, err)
	if len(after.Values["evidence"]) != 0 || string(after.Values["review-note"]) != `"可交付"` {
		t.Fatalf("publish did not apply the authored changes: %+v", after.Values)
	}
	links, err := repo.WorkItems.ListRecordLinks(ctx, workItemActor(admin), project.ID, root.ID, workitemfixture.RecordLinkQueryInput{RelationID: port.RelationID, Direction: port.Direction})
	must(t, err)
	if len(links.Items) != 1 || links.Items[0].Record.ID != replacement.ID {
		t.Fatalf("cardinality-limited replacement did not update the relationship: %+v", links.Items)
	}
	must(t, repo.WorkItems.DeleteLink(ctx, workItemActor(admin), project.ID, newLink))
	empty := getDraft(editor)
	staged := stage(editor, planningbiz.RecordPlanDraftDeliverables{Links: []planningbiz.RecordPlanDraftDeliverableLink{{ProjectPlanDeliverableRelation: port, TargetIDs: []string{stagedTarget.ID}}}})
	if len(staged.Changes) != 1 || staged.Revision == empty.Revision {
		t.Fatalf("staged visible relation did not change the editor's draft: %+v", staged)
	}
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, stagedTarget.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, stagedTarget.ID), true)
	must(t, err)
	hidden := getDraft(editor)
	if !hidden.CanEdit || hidden.CanPublish || hidden.CanReset || len(hidden.Changes) != 0 || hidden.Revision != empty.Revision {
		t.Fatalf("archived staged relation target must not leak through draft GET: %+v", hidden)
	}
}

func TestPlanDraftDeliverablesReplaceVisibilityGrantOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	publisher := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "交付物关联授权")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	const relationID, readyRelationID, fieldID = "source-deliverable", "ready-deliverable", "delivery-class"
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "source", Key: "source", Name: "交付来源", RoleIDs: []string{"lead"}})
	config.Types[0].FieldBindings = append(config.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: fieldID})
	config.Types[0].VisibilityRules = []configmodel.WorkItemVisibilityRule{{ID: "source-lead", Name: "仅交付来源负责人", Match: "always",
		RelatedParticipants: []configmodel.WorkItemRelatedParticipant{
			{RelationID: relationID, Direction: "reverse", RoleIDs: []string{"lead"}},
			{RelationID: readyRelationID, Direction: "reverse", RoleIDs: []string{"lead"}},
		}}}
	config.Fields = append(config.Fields, configmodel.ProjectField{ID: fieldID, Key: fieldID, Name: "交付分类", Kind: "select",
		Options: []configmodel.Option{{ID: "ready", Label: "可交付"}, {ID: "draft", Label: "待确认"}}})
	one := 1
	config.Relations = []configmodel.Relation{
		{ID: relationID, Name: "待确认交付工作项", ReverseName: "待确认交付来源", SourceTypeID: "source",
			TargetTypeID: "delivery", TargetMax: &one, TargetFieldID: fieldID, TargetOptionID: "draft"},
		{ID: readyRelationID, Name: "可交付工作项", ReverseName: "已确认交付来源", SourceTypeID: "source",
			TargetTypeID: "delivery", TargetMax: &one, TargetFieldID: fieldID, TargetOptionID: "ready"},
	}
	port := configmodel.ProjectPlanDeliverableRelation{RelationID: relationID, Direction: "inbound"}
	readyPort := configmodel.ProjectPlanDeliverableRelation{RelationID: readyRelationID, Direction: "inbound"}
	flow := config.Workflows[0].NodeFlow
	flow.PlanDraftPermissions = &configmodel.ProjectPlanDraftPermissions{PublishRoleIDs: []string{"lead"}}
	flow.Nodes[0].PlanDeliverables = &configmodel.ProjectPlanDeliverables{FieldIDs: []string{fieldID, "evidence"}, Relations: []configmodel.ProjectPlanDeliverableRelation{port, readyPort}}
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "交付关联权限项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, publisher.MemberID, "editor")
	must(t, err)
	assignments := map[string][]string{"lead": {publisher.MemberID}}
	first, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "source", Title: "原交付来源", RoleAssignments: assignments}, "")
	must(t, err)
	next, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "source", Title: "新交付来源", RoleAssignments: assignments}, "")
	must(t, err)
	root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "关联授权的交付项", RoleAssignments: assignments,
		Values: map[string]json.RawMessage{fieldID: json.RawMessage(`"draft"`)}}, "")
	must(t, err)
	_, err = repo.WorkItems.Record(ctx, workItemActor(publisher), project.ID, root.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	createReplacementTestLink(t, repo, admin, project.ID, relationID, first.ID, root.ID)
	getDraft := func(actor testworld.Actor) planningbiz.RecordPlanDraft {
		t.Helper()
		draft, err := repo.Planning.RecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID)
		must(t, err)
		return draft
	}
	stageAndPreview := func(value *planningbiz.RecordPlanDraftDeliverables) (planningbiz.PublishRecordPlanDraftInput, planningbiz.RecordPlanDraftRevision) {
		t.Helper()
		staged, err := repo.Planning.SaveRecordPlanDraft(ctx, planningActor(publisher), project.ID, root.ID, planningbiz.SaveRecordPlanDraftInput{Revision: getDraft(publisher).Revision,
			Changes: []planningbiz.RecordPlanDraftEdit{{RowID: "node:" + root.ID + ":intake", Deliverables: value}},
		})
		must(t, err)
		request := planningbiz.PreviewRecordPlanDraftInput{Revision: getDraft(admin).Revision}
		preview, err := repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(admin), project.ID, root.ID, request)
		must(t, err)
		return planningbiz.PublishRecordPlanDraftInput{PreviewRecordPlanDraftInput: request, PreviewHash: preview.PreviewHash}, staged.Revision
	}
	publish := func(value *planningbiz.RecordPlanDraftDeliverables) {
		t.Helper()
		request, _ := stageAndPreview(value)
		_, err := repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(admin), project.ID, root.ID, request)
		must(t, err)
	}
	publish(&planningbiz.RecordPlanDraftDeliverables{
		Links: []planningbiz.RecordPlanDraftDeliverableLink{{ProjectPlanDeliverableRelation: port, TargetIDs: []string{next.ID}}},
	})
	assertReplacementLinks(t, repo, publisher, project.ID, root.ID, "inbound", workitemmodel.Link{RelationID: relationID, SourceID: next.ID, TargetID: root.ID})
	before, err := repo.WorkItems.Record(ctx, workItemActor(publisher), project.ID, root.ID)
	must(t, err)
	ready := map[string]json.RawMessage{fieldID: json.RawMessage(`"ready"`)}
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(publisher), project.ID, root.ID, workitemtx.UpdateRecordTxInput{Revision: before.Revision, Values: ready})
	requireDomainError(t, err, http.StatusConflict, "relation_filter_conflict")
	publish(&planningbiz.RecordPlanDraftDeliverables{Fields: ready, Links: []planningbiz.RecordPlanDraftDeliverableLink{
		{ProjectPlanDeliverableRelation: port, TargetIDs: []string{}},
		{ProjectPlanDeliverableRelation: readyPort, TargetIDs: []string{first.ID}},
	}})
	after, err := repo.WorkItems.Record(ctx, workItemActor(publisher), project.ID, root.ID)
	must(t, err)
	if string(after.Values[fieldID]) != `"ready"` {
		t.Fatalf("published selector field = %s, want ready", after.Values[fieldID])
	}
	readyLink := workitemmodel.Link{RelationID: readyRelationID, SourceID: first.ID, TargetID: root.ID}
	assertReplacementLinks(t, repo, publisher, project.ID, root.ID, "inbound", readyLink)
	stranger, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "source", Title: "未授权交付来源"}, "")
	must(t, err)
	request, publisherRevision := stageAndPreview(&planningbiz.RecordPlanDraftDeliverables{
		Fields: map[string]json.RawMessage{"evidence": json.RawMessage(`"不可写入"`)},
		Links:  []planningbiz.RecordPlanDraftDeliverableLink{{ProjectPlanDeliverableRelation: readyPort, TargetIDs: []string{stranger.ID}}},
	})
	denied := request
	denied.Revision = publisherRevision
	_, err = repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(publisher), project.ID, root.ID, denied)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")

	// The authorized operation writes its field and link changes before the
	// publication event. Rejecting that event must roll back both changes.
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT reject_deliverable_draft_publication
		CHECK (event_type <> 'work_item.plan_published') NOT VALID`)
	must(t, err)
	_, err = repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(admin), project.ID, root.ID, request)
	if err == nil || !strings.Contains(err.Error(), "reject_deliverable_draft_publication") {
		t.Fatalf("publication did not reach the rollback fixture: %v", err)
	}
	assertReplacementLinks(t, repo, publisher, project.ID, root.ID, "inbound", readyLink)
	rolledBack, err := repo.WorkItems.Record(ctx, workItemActor(publisher), project.ID, root.ID)
	must(t, err)
	if len(rolledBack.Values["evidence"]) != 0 {
		t.Fatalf("failed publish persisted a field: %+v", rolledBack.Values)
	}
	if current := getDraft(admin); current.Revision != request.Revision || len(current.Changes) != 1 {
		t.Fatalf("failed publication did not preserve the draft: %+v", current)
	}
}

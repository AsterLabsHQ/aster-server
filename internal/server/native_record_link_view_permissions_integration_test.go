package server_test

import (
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestRecordLinkViewPlanPublicationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	publisher := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "关联视图计划权限")
	must(t, err)

	const relationID, viewID, sourceID = "plan-artifact", "artifacts", "primary"
	config := projectfixture.NodeFlowDefinition()
	config.Types[0].DetailFormID = "delivery-detail"
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "artifact", Key: "artifact", Name: "交付物"})
	config.Relations = append(config.Relations, configmodel.Relation{
		ID: relationID, Name: "计划交付物", ReverseName: "交付计划", SourceTypeID: "delivery", TargetTypeID: "artifact",
	})
	config.Forms = append(config.Forms, configmodel.ProjectForm{ID: "delivery-detail", Key: "delivery-detail", Name: "交付详情", TypeID: "delivery", Context: "detail",
		DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "outputs", Name: "交付",
			RelatedViews: []configmodel.ProjectDetailRelatedView{{ID: viewID, Name: "交付物",
				Sources: []configmodel.ProjectDetailRelatedViewSource{{ID: sourceID, Name: "计划交付物", RelationID: relationID, Direction: "outbound"}},
				Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}}}},
		}}},
	})
	flow := config.Workflows[0].NodeFlow
	flow.PlanDraftPermissions = &configmodel.ProjectPlanDraftPermissions{EditRoleIDs: []string{"developer"}, PublishRoleIDs: []string{"lead"}}
	flow.Nodes[0].PlanDeliverables = &configmodel.ProjectPlanDeliverables{Relations: []configmodel.ProjectPlanDeliverableRelation{{RelationID: relationID, Direction: "outbound"}}}
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "计划交付物项目", SpaceID: space.ID}, release)
	must(t, err)
	for _, actor := range []testworld.Actor{editor, publisher} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	anchor, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "需要发布权限的计划",
		RoleAssignments: map[string][]string{"developer": {editor.MemberID}, "lead": {publisher.MemberID}},
	}, "")
	must(t, err)
	existing, err := createAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "artifact", Title: "编辑者可独立创建的交付物"}, "")
	must(t, err)
	adopted, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	editorRevision := currentWorkItemRevision(t, repo, editor, project.ID, anchor.ID)
	linkInput := workitemfixture.CreateRecordLinkFromViewInput{ViewID: viewID, SourceID: sourceID, RecordID: existing.ID,
		ExpectedConfigRevision: adopted.Revision, ExpectedFormID: "delivery-detail", ExpectedAnchorRevision: editorRevision}
	createInput := workitemmodel.CreateWorkItemInput{TypeID: "artifact", Title: "通过视图创建的交付物", ExpectedConfigRevision: &adopted.Revision,
		InitialLinks: []workitemmodel.CreateRecordInitialLink{{RecordID: anchor.ID, RelationID: relationID, Direction: "reverse", ViewID: viewID, SourceID: sourceID,
			ExpectedFormID: "delivery-detail", ExpectedAnchorRevision: editorRevision}}}
	const idempotencyKey = "create-plan-deliverable-from-view"
	counts := func() [4]int {
		t.Helper()
		var result [4]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM records WHERE (tenant_id, project_id) = ($1, $2)),
			(SELECT count(*) FROM record_links WHERE (tenant_id, project_id) = ($1, $2)),
			(SELECT count(*) FROM event_outbox WHERE (tenant_id, project_id) = ($1, $2) AND event_type IN ('work_item.created', 'work_item.linked')),
			(SELECT count(*) FROM idempotency_keys WHERE (tenant_id, project_id, key) = ($1, $2, $3))`, admin.TenantID, project.ID, idempotencyKey).
			Scan(&result[0], &result[1], &result[2], &result[3]))
		return result
	}
	before := counts()
	_, err = repo.WorkItems.CreateRecordLinkFromView(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, linkInput)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, createInput, idempotencyKey)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	withoutView := createInput
	withoutView.InitialLinks = []workitemmodel.CreateRecordInitialLink{{RecordID: anchor.ID, RelationID: relationID, Direction: "reverse"}}
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, withoutView, idempotencyKey)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	if after := counts(); before != after {
		t.Fatalf("rejected commands changed work items, links, events or receipts: before=%v after=%v", before, after)
	}
	withoutRevision := createInput
	withoutRevision.ExpectedConfigRevision = nil
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, publisher, project.ID, withoutRevision, idempotencyKey)
	requireViewStatus(t, err, http.StatusBadRequest)
	if after := counts(); before != after {
		t.Fatalf("guarded create without a revision committed data: before=%v after=%v", before, after)
	}
	publisherRevision := currentWorkItemRevision(t, repo, publisher, project.ID, anchor.ID)
	linkInput.ExpectedAnchorRevision = publisherRevision
	createInput.InitialLinks[0].ExpectedAnchorRevision = publisherRevision
	_, err = repo.WorkItems.CreateRecordLinkFromView(ctx, workItemActorForAPITest(t, publisher), project.ID, anchor.ID, linkInput)
	must(t, err)
	created, err := createAPITestRecord(t, repo.WorkItems, ctx, publisher, project.ID, createInput, idempotencyKey)
	must(t, err)
	replay, err := createAPITestRecord(t, repo.WorkItems, ctx, publisher, project.ID, createInput, idempotencyKey)
	must(t, err)
	if actual, expected := counts(), [4]int{before[0] + 1, before[1] + 2, before[2] + 3, before[3] + 1}; actual != expected || replay.ID != created.ID {
		t.Fatalf("authorized commands did not commit exactly one record, two links and three related events: actual=%v expected=%v", actual, expected)
	}
}

package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestRecordLinkViewPlanPublicationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	publisher := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "关联视图计划权限")
	must(t, err)

	const relationID, viewID, sourceID = "plan-artifact", "artifacts", "primary"
	config := nodeFlowConfiguration()
	config.Types[0].DetailFormID = "delivery-detail"
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "artifact", Key: "artifact", Name: "交付物"})
	config.Relations = append(config.Relations, store.Relation{
		ID: relationID, Name: "计划交付物", ReverseName: "交付计划", SourceTypeID: "delivery", TargetTypeID: "artifact",
	})
	config.Forms = append(config.Forms, store.ProjectForm{ID: "delivery-detail", Key: "delivery-detail", Name: "交付详情", TypeID: "delivery", Context: "detail",
		DetailLayout: &store.ProjectDetailLayout{Tabs: []store.ProjectDetailLayoutTab{{ID: "outputs", Name: "交付",
			RelatedViews: []store.ProjectDetailRelatedView{{ID: viewID, Name: "交付物",
				Sources: []store.ProjectDetailRelatedViewSource{{ID: sourceID, Name: "计划交付物", RelationID: relationID, Direction: "outbound"}},
				Columns: []store.ProjectRelatedViewColumn{{Kind: "title"}}}},
		}}},
	})
	flow := config.Workflows[0].NodeFlow
	flow.PlanDraftPermissions = &store.ProjectPlanDraftPermissions{EditRoleIDs: []string{"developer"}, PublishRoleIDs: []string{"lead"}}
	flow.Nodes[0].PlanDeliverables = &store.ProjectPlanDeliverables{Relations: []store.ProjectPlanDeliverableRelation{{RelationID: relationID, Direction: "outbound"}}}
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "计划交付物项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, actor := range []store.Principal{editor, publisher} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	anchor, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "需要发布权限的计划",
		RoleAssignments: map[string][]string{"developer": {editor.MemberID}, "lead": {publisher.MemberID}},
	}, "")
	must(t, err)
	existing, err := createRecordForTest(repo, ctx, editor, project.ID, store.CreateRecordInput{TypeID: "artifact", Title: "编辑者可独立创建的交付物"}, "")
	must(t, err)
	adopted, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	editorRevision := readRelatedViewAnchorRevision(t, repo, editor, project.ID, anchor.ID)
	linkInput := workitemfixture.CreateRecordLinkFromViewInput{ViewID: viewID, SourceID: sourceID, RecordID: existing.ID,
		ExpectedConfigRevision: adopted.Revision, ExpectedFormID: "delivery-detail", ExpectedAnchorRevision: editorRevision}
	createInput := store.CreateRecordInput{TypeID: "artifact", Title: "通过视图创建的交付物", ExpectedConfigRevision: &adopted.Revision,
		InitialLinks: []store.CreateRecordInitialLink{{RecordID: anchor.ID, RelationID: relationID, Direction: "reverse", ViewID: viewID, SourceID: sourceID,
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
	_, err = workItemServiceForTest(repo).CreateRecordLinkFromView(ctx, workItemActorForTest(editor), project.ID, anchor.ID, linkInput)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	_, err = createRecordForTest(repo, ctx, editor, project.ID, createInput, idempotencyKey)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	withoutView := createInput
	withoutView.InitialLinks = []store.CreateRecordInitialLink{{RecordID: anchor.ID, RelationID: relationID, Direction: "reverse"}}
	_, err = createRecordForTest(repo, ctx, editor, project.ID, withoutView, idempotencyKey)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	if after := counts(); before != after {
		t.Fatalf("rejected commands changed work items, links, events or receipts: before=%v after=%v", before, after)
	}
	withoutRevision := createInput
	withoutRevision.ExpectedConfigRevision = nil
	_, err = createRecordForTest(repo, ctx, publisher, project.ID, withoutRevision, idempotencyKey)
	requireStatus(t, err, http.StatusBadRequest)
	if after := counts(); before != after {
		t.Fatalf("guarded create without a revision committed data: before=%v after=%v", before, after)
	}
	publisherRevision := readRelatedViewAnchorRevision(t, repo, publisher, project.ID, anchor.ID)
	linkInput.ExpectedAnchorRevision = publisherRevision
	createInput.InitialLinks[0].ExpectedAnchorRevision = publisherRevision
	_, err = workItemServiceForTest(repo).CreateRecordLinkFromView(ctx, workItemActorForTest(publisher), project.ID, anchor.ID, linkInput)
	must(t, err)
	created, err := createRecordForTest(repo, ctx, publisher, project.ID, createInput, idempotencyKey)
	must(t, err)
	replay, err := createRecordForTest(repo, ctx, publisher, project.ID, createInput, idempotencyKey)
	must(t, err)
	if actual, expected := counts(), [4]int{before[0] + 1, before[1] + 2, before[2] + 3, before[3] + 1}; actual != expected || replay.ID != created.ID {
		t.Fatalf("authorized commands did not commit exactly one record, two links and three related events: actual=%v expected=%v", actual, expected)
	}
}

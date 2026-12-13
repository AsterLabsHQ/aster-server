package server_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/nodecomplete"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestAuthorizationReviewElementRollupsHTTPNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	draft := authzWorldResult(world.definitions.ProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID)).require(t)
	saved := authzWorldResult(world.definitions.SaveProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
		configmodel.SaveProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
			Configuration: authzReviewElementDefinition()})).require(t)
	authzWorldResult(world.definitions.PublishProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
		configmodel.PublishProjectDefinitionDraftInput{Revision: saved.Revision, BaseProjectRevision: saved.BaseProjectRevision})).require(t)
	projectPath := "/open/v1/projects/" + world.project.ID
	createReview := func(t *testing.T, title string, visible json.RawMessage) workitemmodel.Record {
		t.Helper()
		return authzWorldResult(createAPITestRecord(world.http.t, world.workItems, world.ctx, world.admin, world.project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "review-spec", Title: title, Values: map[string]json.RawMessage{"include-visible": visible},
			RoleAssignments: map[string][]string{"reviewer": {world.admin.MemberID}},
		}, "")).require(t)
	}
	completeVisibleElement := func(t *testing.T, sourceID string) workitemfixture.Record {
		t.Helper()
		var visibleID string
		if err := world.db.QueryRowContext(world.ctx, `SELECT deliverable_id FROM record_plan_generated_deliverables
			WHERE (tenant_id,project_id,source_id,source_node_id,binding_id)
				=($1,$2,$3,'review','visible-slot')`, world.admin.TenantID, world.project.ID, sourceID).Scan(&visibleID); err != nil {
			t.Fatal(err)
		}
		adminActor := workItemActorForAPITest(t, world.admin)
		visible := authzWorldResult(world.workItems.Record(world.ctx, adminActor, world.project.ID, visibleID)).require(t)
		authzWorldResult(updateAPITestRecord(world.http.t, world.workItems, world.ctx, world.admin, world.project.ID, visibleID, workitemtx.UpdateRecordTxInput{
			Revision: visible.Revision, RoleAssignments: map[string][]string{"decider": {world.admin.MemberID}},
		})).require(t)
		flow := authzWorldResult(world.workItems.RecordNodeSubmissionFlow(world.ctx, adminActor, world.project.ID, visibleID)).require(t)
		index := slices.IndexFunc(flow.Nodes, func(node configmodel.RecordNode) bool { return node.NodeID == "decide" })
		if index < 0 || !flow.Nodes[index].SubmissionRevision.Valid() {
			t.Fatalf("visible deliverable did not expose its submission revision: %+v", flow.Nodes)
		}
		authzWorldResult(world.workItems.EnqueueRecordNodeIntent(world.ctx, adminActor, world.project.ID, visibleID, "decide", visibleID,
			workitemmodel.RecordNodeActionInput{Revision: flow.Nodes[index].SubmissionRevision, Attempt: flow.Nodes[index].Attempt,
				Action: "confirm", ConclusionID: "approve"})).require(t)
		worker := nodecomplete.New(platformdb.NewTxManager(world.db), world.workItems)
		if !authzWorldResult(worker.RunNextRecordNodeIntent(world.ctx)).require(t) {
			t.Fatal("review element confirmation intent was not due")
		}
		return authzWorldResult(world.workItems.Record(world.ctx, adminActor, world.project.ID, visibleID)).require(t)
	}

	t.Run("zero rollup remains stable when a hidden element is linked", func(t *testing.T) {
		root := createReview(t, "零条公开评审要素", json.RawMessage("false"))
		path := projectPath + "/records/" + root.ID + "/plan"
		query := world.get(world.readOnly, path)
		var binding json.RawMessage
		// Keep the private work item and every public fact fixed. Move only the
		// binding, since the normal add command also advances the source revision.
		if err := world.db.QueryRowContext(world.ctx, `DELETE FROM record_plan_generated_deliverables AS binding
			WHERE (tenant_id,project_id,source_id,source_node_id,binding_id)
				=($1,$2,$3,'review','hidden-slot') RETURNING to_jsonb(binding)`,
			world.admin.TenantID, world.project.ID, root.ID).Scan(&binding); err != nil {
			t.Fatal(err)
		}
		before := captureAuthzWorld(t, "plan without a hidden binding", query, http.StatusOK, 1)
		requireAuthzReviewRollup(t, authzReviewNode(t, before[0].Body), 0, 0, 0)
		adminQuery := world.get(world.owner, path)
		adminBefore := captureAuthzWorld(t, "admin without a hidden binding", adminQuery, http.StatusOK, 1)
		requireAuthzReviewRollup(t, authzReviewNode(t, adminBefore[0].Body), 0, 0, 0)

		inserted := authzWorldResult(world.db.ExecContext(world.ctx, `INSERT INTO record_plan_generated_deliverables
			SELECT * FROM jsonb_populate_record(NULL::record_plan_generated_deliverables,$1::jsonb)`,
			binding)).require(t)
		if count := authzWorldResult(inserted.RowsAffected()).require(t); count != 1 {
			t.Fatalf("restored %d hidden binding rows, want one", count)
		}
		after := captureAuthzWorld(t, "plan with a hidden binding", query, http.StatusOK, 1)
		if err := testworld.Equal(before, after); err != nil {
			t.Fatal(err)
		}
		row := authzReviewNode(t, after[0].Body)
		requireAuthzReviewRollup(t, row, 0, 0, 0)
		if row.Status != "active" || len(row.GeneratedDeliverables) != 0 {
			t.Fatalf("public node state changed or a hidden element escaped: %+v", row)
		}
		adminAfter := captureAuthzWorld(t, "admin with a hidden binding", adminQuery, http.StatusOK, 1)
		adminRow := authzReviewNode(t, adminAfter[0].Body)
		requireAuthzReviewRollup(t, adminRow, 1, 0, 0)
		if len(adminRow.GeneratedDeliverables) != 1 || adminRow.GeneratedDeliverables[0].BindingID != "hidden-slot" {
			t.Fatal("the administrator did not see the actual hidden fixture binding")
		}
	})

	t.Run("restricted pinned outcome does not change the visible rollup", func(t *testing.T) {
		root := createReview(t, "有公开要素的评审", json.RawMessage("true"))
		path := projectPath + "/records/" + root.ID + "/plan"
		query, adminQuery := world.get(world.readOnly, path), world.get(world.owner, path)
		visibleID := completeVisibleElement(t, root.ID).ID

		before := captureAuthzWorld(t, "plan with an unreadable passing outcome", query, http.StatusOK, 1)
		visibleRow := authzReviewNode(t, before[0].Body)
		requireAuthzReviewRollup(t, visibleRow, 1, 0, 0)
		if visibleRow.Status != "active" || len(visibleRow.GeneratedDeliverables) != 1 {
			t.Fatalf("the readable source and element are missing: %+v", visibleRow)
		}
		element := visibleRow.GeneratedDeliverables[0]
		if element.RecordID != visibleID || element.Status != "done" || element.StatusCategory != "done" ||
			element.Conclusion != nil || element.ConclusionNodeID != "" || element.RequireConclusion != "" || element.GateState != "" {
			t.Fatalf("public state or pinned outcome visibility is wrong: %+v", element)
		}
		adminBefore := captureAuthzWorld(t, "admin with passing pinned outcome", adminQuery, http.StatusOK, 1)
		adminRow := authzReviewNode(t, adminBefore[0].Body)
		requireAuthzReviewRollup(t, adminRow, 2, 1, 0)
		requireAuthzPinnedOutcome(t, adminRow, configengine.NodeConclusionPassed, planningmodel.PlanDeliverableGateSatisfied)

		// Vary only the restricted conclusion. The completed element and its
		// source stay in the same public states, with unchanged clocks/revisions.
		updated := authzWorldResult(world.db.ExecContext(world.ctx, `UPDATE record_node_attempts
			SET snapshot=jsonb_set(snapshot,'{conclusion}',(snapshot->'conclusion') ||
				jsonb_build_object('optionId','decline','outcome',$4::text))
			WHERE (tenant_id,project_id,record_id,current_node_id)=($1,$2,$3,'decide')
				AND snapshot->'conclusion'->>'optionId'='approve'`,
			world.admin.TenantID, world.project.ID, visibleID, configengine.NodeConclusionFailed)).require(t)
		if count := authzWorldResult(updated.RowsAffected()).require(t); count != 1 {
			t.Fatalf("changed %d private conclusions, want one", count)
		}

		after := captureAuthzWorld(t, "plan with an unreadable failing outcome", query, http.StatusOK, 1)
		if err := testworld.Equal(before, after); err != nil {
			t.Fatal(err)
		}
		adminAfter := captureAuthzWorld(t, "admin with failing pinned outcome", adminQuery, http.StatusOK, 1)
		adminRow = authzReviewNode(t, adminAfter[0].Body)
		requireAuthzReviewRollup(t, adminRow, 2, 0, 1)
		requireAuthzPinnedOutcome(t, adminRow, configengine.NodeConclusionFailed, planningmodel.PlanDeliverableGateUnmet)

		// Keep the pin, its failed outcome, and all readable data fixed. An
		// unreadable conclusion requirement must not control field presence.
		unrequired := authzWorldResult(world.db.ExecContext(world.ctx, `UPDATE record_plan_generated_deliverables
			SET require_conclusion=''
			WHERE (tenant_id,project_id,source_id,source_node_id,binding_id,deliverable_id)
				=($1,$2,$3,'review','visible-slot',$4)
				AND require_conclusion=$5`, world.admin.TenantID, world.project.ID, root.ID, visibleID,
			configengine.PlanDeliverableConclusionPassed)).require(t)
		if count := authzWorldResult(unrequired.RowsAffected()).require(t); count != 1 {
			t.Fatalf("cleared %d private conclusion requirements, want one", count)
		}
		withoutRequirement := captureAuthzWorld(t, "plan without an unreadable conclusion requirement", query, http.StatusOK, 1)
		if err := testworld.Equal(after, withoutRequirement); err != nil {
			t.Fatal(err)
		}
		adminWithoutRequirement := captureAuthzWorld(t, "admin without the conclusion requirement", adminQuery, http.StatusOK, 1)
		adminRow = authzReviewNode(t, adminWithoutRequirement[0].Body)
		requireAuthzReviewRollup(t, adminRow, 2, 1, 0)
		requireAuthzPinnedOutcome(t, adminRow, configengine.NodeConclusionFailed, planningmodel.PlanDeliverableGateSatisfied)
	})

	t.Run("editor sees the public archived gate without the restricted conclusion", func(t *testing.T) {
		root := createReview(t, "有已归档要素的评审", json.RawMessage("true"))
		path := projectPath + "/records/" + root.ID + "/plan"
		visible := completeVisibleElement(t, root.ID)
		adminActor := workItemActorForAPITest(t, world.admin)
		current := authzWorldResult(world.workItems.Record(world.ctx, adminActor, world.project.ID, visible.ID)).require(t)
		archived := authzWorldResult(world.workItems.SetRecordArchived(world.ctx, adminActor, world.project.ID,
			visible.ID, current.WorkItemRevision, true)).require(t)
		if archived.ArchivedAt == nil {
			t.Fatal("archive operation left the element active")
		}

		editorPlan := captureAuthzWorld(t, "editor plan with a readable archived element", world.get(world.reader, path), http.StatusOK, 1)
		editorRow := authzReviewNode(t, editorPlan[0].Body)
		requireAuthzReviewRollup(t, editorRow, 1, 0, 1)
		if editorRow.Status != "active" || len(editorRow.GeneratedDeliverables) != 1 {
			t.Fatalf("archiving the element changed public source state or visibility: %+v", editorRow)
		}
		element := editorRow.GeneratedDeliverables[0]
		if element.RecordID != visible.ID || !element.Archived || element.StatusCategory != "done" ||
			element.GateState != planningmodel.PlanDeliverableGateUnmet || element.Conclusion != nil ||
			element.ConclusionNodeID != "" || element.RequireConclusion != "" {
			t.Fatalf("archived gate or restricted conclusion projection is wrong: %+v", element)
		}
		adminPlan := captureAuthzWorld(t, "admin plan with the archived element", world.get(world.owner, path), http.StatusOK, 1)
		adminRow := authzReviewNode(t, adminPlan[0].Body)
		requireAuthzReviewRollup(t, adminRow, 2, 0, 1)
		requireAuthzPinnedOutcome(t, adminRow, configengine.NodeConclusionPassed, planningmodel.PlanDeliverableGateUnmet)
	})
}

func authzReviewElementDefinition() configmodel.ProjectDefinition {
	statuses := []configmodel.WorkflowStatus{
		{ID: "queued", Name: "待处理", Category: "todo"},
		{ID: "running", Name: "处理中", Category: "in_progress"},
		{ID: "done", Name: "完成", Category: "done"},
	}
	return configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{
			{ID: "review-spec", Key: "review-spec", Name: "评审工作项", RoleIDs: []string{"reviewer"},
				WorkflowIDs: []string{"review-flow"}, DefaultWorkflowID: "review-flow",
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "include-visible"}}},
			{ID: "visible-element", Key: "visible-element", Name: "公开要素", RoleIDs: []string{"decider"},
				WorkflowIDs: []string{"decide-flow"}, DefaultWorkflowID: "decide-flow"},
			{ID: "hidden-element", Key: "hidden-element", Name: "私密要素", Visibility: "participants", RoleIDs: []string{"decider"},
				WorkflowIDs: []string{"decide-flow"}, DefaultWorkflowID: "decide-flow"},
		},
		Fields: []configmodel.ProjectField{{ID: "include-visible", Key: "include-visible", Name: "生成公开要素", Kind: "boolean"}},
		Roles: []configmodel.ProjectRoleDefinition{
			{ID: "reviewer", Key: "reviewer", Name: "评审负责人"},
			{ID: "decider", Key: "decider", Name: "结论负责人"},
		},
		Workflows: []configmodel.ProjectWorkflow{
			{ID: "review-flow", Key: "review-flow", Name: "评审流程", InitialStatusID: "queued", Statuses: statuses,
				NodeFlow: &configmodel.ProjectNodeFlow{
					StartNodeID: "review", InProgressStatusID: "running", CompletedStatusID: "done",
					Nodes: []configmodel.ProjectWorkflowNode{{
						ID: "review", Name: "公开评审节点", Completion: "any", RoleIDs: []string{"reviewer"},
						PlanDeliverables: &configmodel.ProjectPlanDeliverables{Generate: []configmodel.ProjectPlanDeliverableGeneration{
							{ID: "hidden-slot", TargetTypeID: "hidden-element", Title: "私密生成要素"},
							{ID: "visible-slot", TargetTypeID: "visible-element", WorkflowID: "decide-flow", Title: "公开生成要素",
								RequireCompletion: true, ConclusionNodeID: "decide", RequireConclusion: configengine.PlanDeliverableConclusionPassed,
								Conditions: []configmodel.ProjectNodeCondition{{FieldID: "include-visible", Equals: json.RawMessage("true")}}},
						}},
					}},
				}},
			{ID: "decide-flow", Key: "decide-flow", Name: "结论流程", InitialStatusID: "queued", Statuses: statuses,
				NodeFlow: &configmodel.ProjectNodeFlow{
					StartNodeID: "decide", InProgressStatusID: "running", CompletedStatusID: "done",
					Nodes: []configmodel.ProjectWorkflowNode{{
						ID: "decide", Name: "受限结论节点", Completion: "any", RoleIDs: []string{"decider"}, Restricted: true,
						Conclusion: &configmodel.ProjectNodeConclusion{Options: []configmodel.ProjectNodeConclusionOption{
							{ID: "approve", Name: "同意", Outcome: configengine.NodeConclusionPassed},
							{ID: "decline", Name: "拒绝", Outcome: configengine.NodeConclusionFailed},
						}},
					}},
				}},
		},
	}
}

func authzReviewNode(t *testing.T, body []byte) planningbiz.RecordPlanRow {
	t.Helper()
	if bytes.Contains(body, []byte(`"elementsHidden"`)) {
		t.Fatal("plan exposed the retired hidden-element indicator")
	}
	var plan planningbiz.RecordPlan
	if err := json.Unmarshal(body, &plan); err != nil {
		t.Fatal(err)
	}
	for _, row := range plan.Rows {
		if row.NodeID == "review" && row.Kind == "node" {
			return row
		}
	}
	t.Fatal("plan is missing its readable review node")
	return planningbiz.RecordPlanRow{}
}

func requireAuthzReviewRollup(t *testing.T, row planningbiz.RecordPlanRow, total, satisfied, blocking int) {
	t.Helper()
	if row.ElementsTotal == nil || *row.ElementsTotal != total || row.ElementsSatisfied == nil ||
		*row.ElementsSatisfied != satisfied || row.ElementsBlocking == nil || *row.ElementsBlocking != blocking {
		t.Fatalf("rollup should be total/satisfied/blocking %d/%d/%d: %+v", total, satisfied, blocking, row)
	}
}

func requireAuthzPinnedOutcome(t *testing.T, row planningbiz.RecordPlanRow, outcome, gate string) {
	t.Helper()
	for _, element := range row.GeneratedDeliverables {
		if element.BindingID == "visible-slot" {
			if element.StatusCategory != "done" || element.Conclusion == nil || element.Conclusion.Outcome != outcome || element.GateState != gate {
				t.Fatalf("administrator got the wrong unfiltered pinned outcome: %+v", element)
			}
			return
		}
	}
	t.Fatal("administrator plan is missing the readable element")
}

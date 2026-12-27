package planning_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPlanDeliverableGenerationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	owner := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	observer := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "交付物生成配置")
	must(t, err)

	configuration := projectfixture.NodeFlowDefinition()
	configuration.Fields = append(configuration.Fields, configmodel.ProjectField{ID: "review-kind", Key: "review_kind", Name: "评审类别", Kind: "text"})
	configuration.Types = append(configuration.Types,
		configmodel.ProjectWorkItemType{ID: "task", Key: "task", Name: "任务", IsTask: true, PlanDeliverables: &configmodel.ProjectPlanDeliverables{
			Generate: []configmodel.ProjectPlanDeliverableGeneration{{ID: "task-package", TargetTypeID: "artifact", WorkflowID: "artifact-review", Title: "任务送审包"}},
		}},
		configmodel.ProjectWorkItemType{ID: "artifact", Key: "artifact", Name: "交付件", WorkflowIDs: []string{"artifact-review"}, DefaultWorkflowID: "artifact-review",
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "review-kind", Required: true, DefaultValue: json.RawMessage(`"质检审查"`)}},
			ActionPolicy:  &configmodel.WorkItemActionPolicy{Create: &configmodel.WorkItemActionRule{}},
		})
	configuration.Workflows = append(configuration.Workflows, configmodel.ProjectWorkflow{ID: "artifact-review", Key: "artifact_review", Name: "交付件评审",
		InitialStatusID: "pending", Statuses: []configmodel.WorkflowStatus{
			{ID: "pending", Name: "待审批", Category: "todo"}, {ID: "accepted", Name: "已通过", Category: "done"},
		}, Transitions: []configmodel.ProjectWorkflowTransition{{From: "pending", To: "accepted"}},
	})
	intake := &configuration.Workflows[0].NodeFlow.Nodes[0]
	intake.Restricted = true
	intake.PlanDeliverables = &configmodel.ProjectPlanDeliverables{Generate: []configmodel.ProjectPlanDeliverableGeneration{{
		ID: "node-package", TargetTypeID: "artifact", WorkflowID: "artifact-review", Title: "节点送审包",
	}}}
	release := publishPlanTemplate(t, repo, admin, space.ID, configuration)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "交付物生成项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, owner.MemberID, "editor")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, observer.MemberID, "viewer")
	must(t, err)
	projectConfig, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)

	assertCreationCounts := func(wantRecords, wantArtifacts int) {
		t.Helper()
		var records, artifacts, created int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM records WHERE (tenant_id,project_id)=($1,$2)),
			(SELECT count(*) FROM records WHERE (tenant_id,project_id)=($1,$2) AND type_id='artifact'),
			(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2) AND event_type='work_item.created')`,
			admin.TenantID, project.ID).Scan(&records, &artifacts, &created))
		if records != wantRecords || created != wantRecords || artifacts != wantArtifacts {
			t.Fatalf("expected %d work items and creation events, including %d artifacts; got records=%d, events=%d, artifacts=%d",
				wantRecords, wantArtifacts, records, created, artifacts)
		}
	}
	input := workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "交付计划",
		RoleAssignments: map[string][]string{"lead": {owner.MemberID}}}
	memberInput := input
	memberInput.RoleAssignments = nil
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, memberInput, "forbidden-generated-artifact")
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	assertCreationCounts(0, 0)

	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT reject_generated_artifact_event
		CHECK (event_type <> 'work_item.created' OR payload #>> '{data,typeId}' <> 'artifact') NOT VALID`)
	must(t, err)
	const rootKey = "retry-generated-artifact"
	if _, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, input, rootKey); err == nil {
		t.Fatal("expected a generated artifact event failure to abort source creation")
	}
	assertCreationCounts(0, 0)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT reject_generated_artifact_event`)
	must(t, err)
	root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, input, rootKey)
	must(t, err)
	replay, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, input, rootKey)
	must(t, err)
	if replay.ID != root.ID {
		t.Fatalf("source creation replay produced %s instead of %s", replay.ID, root.ID)
	}
	assertCreationCounts(2, 1)

	child, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "task", OwnerID: root.ID, Title: "交付任务"}, "create-artifact-task")
	must(t, err)
	assertCreationCounts(4, 2)
	planFor := func(actor testworld.Actor) planningbiz.RecordPlan {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(actor), project.ID, root.ID)
		must(t, err)
		return plan
	}
	rowFor := func(plan planningbiz.RecordPlan, id string) planningbiz.RecordPlanRow {
		t.Helper()
		index := slices.IndexFunc(plan.Rows, func(row planningbiz.RecordPlanRow) bool { return row.ID == id })
		if index == -1 {
			t.Fatalf("plan is missing row %s", id)
		}
		return plan.Rows[index]
	}
	nodeRowID, taskRowID := "node:"+root.ID+":intake", "record:"+child.ID
	plan := planFor(admin)
	checkArtifact := func(rowID, bindingID, title string) planningbiz.RecordPlanGeneratedDeliverable {
		t.Helper()
		items := rowFor(plan, rowID).GeneratedDeliverables
		if len(items) != 1 {
			t.Fatalf("row %s has %d generated artifacts, want 1", rowID, len(items))
		}
		item := items[0]
		if item.BindingID != bindingID || item.SourceConfigRevision != projectConfig.Revision || item.TypeID != "artifact" || item.Title != title ||
			item.Status != "pending" || item.StatusName != "待审批" || item.StatusCategory != "todo" {
			t.Fatalf("row %s has incorrect generated artifact metadata: %+v", rowID, item)
		}
		record, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, item.RecordID)
		must(t, err)
		if record.OwnerID != "" || record.WorkflowID != "artifact-review" || string(record.Values["review-kind"]) != `"质检审查"` {
			t.Fatalf("generated artifact did not get its own workflow and type defaults: %+v", record)
		}
		var storedID string
		must(t, db.QueryRowContext(ctx, `SELECT id FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
			admin.TenantID, project.ID, record.ID).Scan(&storedID))
		if storedID != record.ID || storedID == record.Title {
			t.Fatalf("generated artifact has inconsistent stored ID %q and record ID %q", storedID, record.ID)
		}
		return item
	}
	nodeArtifact := checkArtifact(nodeRowID, "node-package", "节点送审包")
	taskArtifact := checkArtifact(taskRowID, "task-package", "任务送审包")
	if nodeArtifact.RecordID == taskArtifact.RecordID {
		t.Fatal("different activities share a generated work item")
	}
	for _, row := range plan.Rows {
		if row.ID != nodeRowID && row.ID != taskRowID && len(row.GeneratedDeliverables) != 0 {
			t.Fatalf("generated deliverable appeared on the wrong activity: %+v", row)
		}
	}

	accessibleNode := rowFor(planFor(owner), nodeRowID).GeneratedDeliverables
	if len(accessibleNode) != 1 || accessibleNode[0].RecordID != nodeArtifact.RecordID {
		t.Fatal("node owner cannot see the generated artifact")
	}
	observerPlan := planFor(observer)
	if len(rowFor(observerPlan, nodeRowID).GeneratedDeliverables) != 0 || len(rowFor(observerPlan, taskRowID).GeneratedDeliverables) != 1 {
		t.Fatal("plan did not filter only the restricted activity's artifact")
	}
	// The observer can still read the ordinary artifact. Only the provenance
	// from the restricted node is excluded from their plan projection.
	_, err = repo.WorkItems.Record(ctx, workItemActor(observer), project.ID, nodeArtifact.RecordID)
	must(t, err)
	artifact, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, taskArtifact.RecordID)
	must(t, err)
	accepted := "accepted"
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, artifact.ID, workitemtx.UpdateRecordTxInput{Revision: artifact.Revision, Status: &accepted})
	must(t, err)
	completed := rowFor(planFor(observer), taskRowID).GeneratedDeliverables
	if len(completed) != 1 || completed[0].Status != accepted || completed[0].StatusName != "已通过" || completed[0].StatusCategory != "done" {
		t.Fatalf("plan did not project the artifact's current independent workflow status: %+v", completed)
	}

	nextDraft := readProjectDefinition(t, repo, admin, project.ID)
	nextDraft.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables.Generate[0].Title = "新版节点送审包"
	nextRelease := publishPlanTemplate(t, repo, admin, space.ID, nextDraft)
	adopted, err := adoptPlanDefinition(ctx, repo, admin, project.ID, projectConfig.Revision, *nextRelease.Definition)
	must(t, err)
	previous := rowFor(planFor(admin), nodeRowID).GeneratedDeliverables
	if len(previous) != 1 || previous[0] != nodeArtifact {
		t.Fatalf("adopting the next configuration rewrote existing artifact provenance: %+v", previous)
	}
	fresh, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, input, "generate-with-upgraded-config")
	must(t, err)
	freshPlan, err := repo.Planning.RecordPlan(ctx, planningActor(admin), project.ID, fresh.ID)
	must(t, err)
	newItems := rowFor(freshPlan, "node:"+fresh.ID+":intake").GeneratedDeliverables
	if len(newItems) != 1 || newItems[0].Title != "新版节点送审包" || newItems[0].SourceConfigRevision != adopted.Revision || newItems[0].RecordID == nodeArtifact.RecordID {
		t.Fatalf("new source did not get the adopted binding: %+v", newItems)
	}
	assertCreationCounts(6, 3)
}

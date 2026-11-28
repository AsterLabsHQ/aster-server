package store_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseRecordWorkflowMigrationBatch(t *testing.T, db *sql.DB, repo *store.Store, owner, editor store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := repo.CreateSpace(ctx, owner, "批量流程升级空间")
	must(t, err)
	v1 := publishAccessPolicyRelease(t, repo, owner, space.ID, batchWorkflowMigrationConfiguration())
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "工作项流程迁移", SpaceID: space.ID, SpaceReleaseRevision: v1.Revision,
	})
	must(t, err)
	_, err = repo.SetProjectMember(ctx, owner, project.ID, editor.MemberID, "editor")
	must(t, err)

	nodeRecord, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{
		Title: "正在会签的交付", TypeID: "delivery",
		Values:          map[string]json.RawMessage{"evidence": json.RawMessage(`"之前已提交的验证记录"`)},
		RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "qa": {owner.MemberID, editor.MemberID}},
	}, "")
	must(t, err)
	oldFlow, err := repo.ActOnRecordNode(ctx, owner, project.ID, nodeRecord.ID, "intake", store.RecordNodeActionInput{
		Revision: nodeRecord.Revision, Attempt: 1, Action: "confirm",
	})
	must(t, err)
	oldFlow, err = repo.ActOnRecordNode(ctx, owner, project.ID, nodeRecord.ID, "review", store.RecordNodeActionInput{
		Revision: oldFlow.Revision, Attempt: 1, Action: "confirm",
	})
	must(t, err)
	if oldFlow.Status != "building" || len(workflowBatchAttempt(t, oldFlow, "review", 1).Votes) != 1 {
		t.Fatalf("source workflow did not reach a partially signed node: %+v", oldFlow)
	}

	statusRecord, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{Title: "状态流缺陷", TypeID: "issue"}, "")
	must(t, err)
	reviewing := "reviewing"
	statusRecord, err = repo.UpdateRecord(ctx, owner, project.ID, statusRecord.ID, store.UpdateRecordInput{
		Revision: statusRecord.Revision, Status: &reviewing,
	})
	must(t, err)
	beforeAdoption, err := repo.Config(ctx, owner, project.ID)
	must(t, err)
	v2Config := v1.Configuration
	graph := v2Config.Workflows[0].NodeFlow
	graph.Nodes[1].ID, graph.Nodes[1].Name = "quality-review", "新版会签"
	graph.Nodes = append(graph.Nodes, store.SpaceWorkflowNode{
		ID: "validate-evidence", Name: "核对验证记录", Completion: "any", RoleIDs: []string{"lead"}, FormID: "evidence-form",
	})
	graph.Edges = []store.SpaceNodeEdge{{From: "intake", To: "validate-evidence"}, {From: "validate-evidence", To: "quality-review"}}
	statusWorkflow := &v2Config.Workflows[1]
	statusWorkflow.Statuses[1] = store.WorkflowStatus{ID: "validation", Name: "待验证", Category: "in_progress"}
	statusWorkflow.Transitions = []store.SpaceWorkflowTransition{{From: "open", To: "validation"}, {From: "validation", To: "closed"}}
	v2 := publishAccessPolicyRelease(t, repo, owner, space.ID, v2Config)
	adopted, err := repo.AdoptProjectSpaceRelease(ctx, owner, project.ID, beforeAdoption.Revision, v2.Revision)
	must(t, err)

	input := store.RecordWorkflowMigrationInput{
		ExpectedConfigRevision: adopted.Revision,
		Records: []store.RecordWorkflowMigrationRecordInput{
			{RecordID: nodeRecord.ID, ExpectedRevision: oldFlow.Revision, CompleteNodeIDs: []string{"validate-evidence"},
				NodeMappings: []store.RecordWorkflowMigrationNodeMapping{{SourceNodeID: "review", TargetNodeID: "quality-review"}}},
			{RecordID: statusRecord.ID, ExpectedRevision: statusRecord.Revision},
		},
	}
	_, err = repo.PreviewRecordWorkflowMigration(ctx, editor, project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	unmapped, err := repo.PreviewRecordWorkflowMigration(ctx, owner, project.ID, input)
	must(t, err)
	if unmapped.CanApply || len(unmapped.Items) != 2 ||
		!slices.ContainsFunc(unmapped.Items[1].Issues, func(issue store.ProjectSpaceReleaseIssue) bool {
			return issue.Code == "workflow_migration_status_required"
		}) {
		t.Fatalf("batch preview failed to require an explicit missing status mapping: %+v", unmapped)
	}

	input.Records[1].TargetStatusID = "validation"
	preview, err := repo.PreviewRecordWorkflowMigration(ctx, owner, project.ID, input)
	must(t, err)
	verifyWorkflowBatchPreview(t, preview, v2.Revision)
	updatedTitle := "手动更新过的状态流缺陷"
	edited, err := repo.UpdateRecord(ctx, owner, project.ID, statusRecord.ID, store.UpdateRecordInput{
		Revision: statusRecord.Revision, Title: &updatedTitle,
	})
	must(t, err)
	_, err = repo.ApplyRecordWorkflowMigration(ctx, owner, project.ID, input, preview.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_workflow_migration_preview")
	input.Records[1].ExpectedRevision = edited.Revision
	_, err = repo.ApplyRecordWorkflowMigration(ctx, owner, project.ID, input, preview.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_workflow_migration_preview")

	preview, err = repo.PreviewRecordWorkflowMigration(ctx, owner, project.ID, input)
	must(t, err)
	verifyWorkflowBatchPreview(t, preview, v2.Revision)
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT reject_batch_workflow_migration
		CHECK (event_type <> 'work_item.workflow_migrated' OR details->>'previousStatus' <> 'reviewing') NOT VALID`)
	must(t, err)
	_, auditFailure := repo.ApplyRecordWorkflowMigration(ctx, owner, project.ID, input, preview.PreviewHash)
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events DROP CONSTRAINT reject_batch_workflow_migration`)
	must(t, err)
	if auditFailure == nil {
		t.Fatal("forcing the second audit write to fail unexpectedly allowed migration")
	}
	rolledBack, err := repo.RecordNodeFlow(ctx, owner, project.ID, nodeRecord.ID)
	must(t, err)
	rolledBackStatus, err := repo.Record(ctx, owner, project.ID, statusRecord.ID)
	must(t, err)
	if !reflect.DeepEqual(rolledBack, oldFlow) || rolledBackStatus.Revision != edited.Revision || rolledBackStatus.Status != reviewing {
		t.Fatalf("failure left a partial batch: node=%+v status=%+v", rolledBack, rolledBackStatus)
	}
	var receipts int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_workflow_migrations WHERE tenant_id=$1 AND project_id=$2`,
		owner.TenantID, project.ID).Scan(&receipts))
	if receipts != 0 {
		t.Fatalf("failed batch left %d migration receipts", receipts)
	}
	result, err := repo.ApplyRecordWorkflowMigration(ctx, owner, project.ID, input, preview.PreviewHash)
	must(t, err)
	if len(result.Items) != 2 || result.Items[1].Title != edited.Title || result.Items[1].Status != "validation" ||
		result.Items[1].Revision != edited.Revision+1 || result.Items[0].Revision != oldFlow.Revision+1 ||
		string(result.Items[0].Values["evidence"]) != `"之前已提交的验证记录"` {
		t.Fatalf("successful migration did not preserve values or apply both rows: %+v", result)
	}
	var initialPin, currentPin int64
	must(t, db.QueryRowContext(ctx, `SELECT config_revision, flow_config_revision FROM records WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
		owner.TenantID, project.ID, nodeRecord.ID).Scan(&initialPin, &currentPin))
	if initialPin != beforeAdoption.Revision || currentPin != adopted.Revision {
		t.Fatalf("creation schema pin was overwritten or workflow pin not advanced: %d %d", initialPin, currentPin)
	}
	var publicBody []byte
	must(t, db.QueryRowContext(ctx, `SELECT customer_payload FROM event_outbox
		WHERE tenant_id=$1 AND project_id=$2 AND event_type='work_item.workflow_migrated'
		AND payload #>> '{resource,id}'=$3`, owner.TenantID, project.ID, nodeRecord.ID).Scan(&publicBody))
	var publicEvent store.SubscriptionEvent
	must(t, json.Unmarshal(publicBody, &publicEvent))
	if publicEvent.Resource.ID != nodeRecord.ID || publicEvent.Resource.Revision != oldFlow.Revision+1 ||
		len(publicEvent.Data) != 4 || string(publicEvent.Data["workflowId"]) != `"delivery-flow"` ||
		len(publicEvent.Data["nodeChanges"]) != 0 || len(publicEvent.Data["roleChanges"]) != 0 {
		t.Fatalf("customer event failed to project safe migration metadata: %s", publicBody)
	}
	verifyWorkflowBatchNodeHistory(t, repo, owner, editor, project.ID, nodeRecord.ID, v2.Revision)
	closed := "closed"
	end, err := repo.UpdateRecord(ctx, owner, project.ID, statusRecord.ID, store.UpdateRecordInput{
		Revision: result.Items[1].Revision, Status: &closed,
	})
	must(t, err)
	if end.Status != closed || end.SpaceReleaseRevision != v2.Revision {
		t.Fatalf("migrated status flow cannot continue correctly: %+v", end)
	}
}

func batchWorkflowMigrationConfiguration() store.SpaceConfiguration {
	return store.SpaceConfiguration{
		Revision: 1,
		Types: []store.SpaceType{
			{ID: "delivery", Key: "delivery", Name: "交付事项", FieldBindings: []store.SpaceFieldBinding{{FieldID: "evidence"}},
				RoleIDs: []string{"lead", "qa"}, WorkflowIDs: []string{"delivery-flow"}, DefaultWorkflowID: "delivery-flow"},
			{ID: "issue", Key: "issue", Name: "缺陷", WorkflowIDs: []string{"issue-flow"}, DefaultWorkflowID: "issue-flow"},
		},
		Fields: []store.SpaceField{{ID: "evidence", Key: "evidence", Name: "验证记录", Kind: "text"}},
		Roles: []store.SpaceRole{
			{ID: "lead", Key: "lead", Name: "负责人"},
			{ID: "qa", Key: "qa", Name: "验证人", Multiple: true},
		},
		Workflows: []store.SpaceWorkflow{
			{ID: "delivery-flow", Key: "delivery-flow", Name: "交付流程", InitialStatusID: "draft", Statuses: []store.WorkflowStatus{
				{ID: "draft", Name: "待开始", Category: "todo"}, {ID: "building", Name: "处理中", Category: "in_progress"},
				{ID: "released", Name: "已交付", Category: "done"},
			}, NodeFlow: &store.SpaceNodeFlow{
				StartNodeID: "intake", InProgressStatusID: "building", CompletedStatusID: "released",
				Nodes: []store.SpaceWorkflowNode{
					{ID: "intake", Name: "受理", Completion: "any", RoleIDs: []string{"lead"}},
					{ID: "review", Name: "会签", Completion: "all", RoleIDs: []string{"qa"}},
				},
				Edges: []store.SpaceNodeEdge{{From: "intake", To: "review"}},
			}},
			{ID: "issue-flow", Key: "issue-flow", Name: "缺陷流程", InitialStatusID: "open", Statuses: []store.WorkflowStatus{
				{ID: "open", Name: "待处理", Category: "todo"}, {ID: "reviewing", Name: "验证中", Category: "in_progress"},
				{ID: "closed", Name: "已关闭", Category: "done"},
			}, Transitions: []store.SpaceWorkflowTransition{{From: "open", To: "reviewing"}, {From: "reviewing", To: "closed"}}},
		},
		Forms: []store.SpaceForm{{ID: "evidence-form", Key: "evidence-form", Name: "验证记录表单", TypeID: "delivery",
			Context: "transition", Fields: []store.SpaceFormField{{FieldID: "evidence", Required: true}}}},
	}
}

func verifyWorkflowBatchPreview(t *testing.T, preview store.RecordWorkflowMigrationPreview, version int64) {
	t.Helper()
	if !preview.CanApply || len(preview.PreviewHash) != 64 || preview.TargetSpaceReleaseRevision != version ||
		len(preview.Items) != 2 || preview.Items[0].Action != "migrate" || preview.Items[1].Action != "migrate" ||
		preview.Items[1].TargetStatusID != "validation" {
		t.Fatalf("expected applicable mixed batch: %+v", preview)
	}
	for _, expected := range []struct{ id, state, disposition string }{
		{"intake", "completed", "carried"},
		{"quality-review", "active", "restarted"},
		{"validate-evidence", "completed", "confirmed_by_migration"},
	} {
		if !slices.ContainsFunc(preview.Items[0].NodeChanges, func(change store.RecordWorkflowMigrationNodeChange) bool {
			return change.TargetNodeID == expected.id && change.State == expected.state && change.Disposition == expected.disposition
		}) {
			t.Fatalf("preview lacks expected node migration %+v: %+v", expected, preview.Items[0].NodeChanges)
		}
	}
}

func workflowBatchAttempt(t *testing.T, flow store.RecordNodeFlow, id string, attempt int) store.RecordNodeAttempt {
	t.Helper()
	for _, value := range flow.Attempts {
		if value.NodeID == id && value.Attempt == attempt {
			return value
		}
	}
	t.Fatalf("missing node %s attempt %d in %+v", id, attempt, flow.Attempts)
	return store.RecordNodeAttempt{}
}

func verifyWorkflowBatchNodeHistory(t *testing.T, repo *store.Store, owner, editor store.Principal, projectID, recordID string, version int64) {
	t.Helper()
	ctx := t.Context()
	flow, err := repo.RecordNodeFlow(ctx, owner, projectID, recordID)
	must(t, err)
	prior := workflowBatchAttempt(t, flow, "review", 1)
	current := workflowBatchAttempt(t, flow, "quality-review", 1)
	carried := workflowBatchAttempt(t, flow, "intake", 2)
	if flow.SpaceReleaseRevision != version || len(prior.Votes) != 1 || prior.Votes[0].MemberID != owner.MemberID ||
		!prior.ArchivedByWorkflowMigration || prior.InvalidatedAt == nil || current.MigratedFrom == nil ||
		current.MigratedFrom.NodeID != "review" || len(current.Votes) != 0 ||
		carried.MigratedFrom == nil || carried.MigratedFrom.Attempt != 1 || len(carried.Votes) != 0 {
		t.Fatalf("old approvals or new attempt provenance are incorrect: %+v", flow)
	}
	flow, err = repo.ActOnRecordNode(ctx, editor, projectID, recordID, current.NodeID, store.RecordNodeActionInput{
		Revision: flow.Revision, Attempt: current.Attempt, Action: "confirm",
	})
	must(t, err)
	if flow.Status != "building" {
		t.Fatalf("historical partial confirmation counted toward the new quorum: %+v", flow)
	}
	flow, err = repo.ActOnRecordNode(ctx, owner, projectID, recordID, current.NodeID, store.RecordNodeActionInput{
		Revision: flow.Revision, Attempt: current.Attempt, Action: "confirm",
	})
	must(t, err)
	if flow.Status != "released" || len(workflowBatchAttempt(t, flow, current.NodeID, current.Attempt).Votes) != 2 {
		t.Fatalf("new node flow cannot complete normally: %+v", flow)
	}
}

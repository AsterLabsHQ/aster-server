package store_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/notificationfixture"
)

func exerciseRecordWorkflowMigrationBatch(t *testing.T, db *sql.DB, repo *store.Store, notifications *notificationfixture.Service, owner, editor store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "批量流程升级空间")
	must(t, err)
	v1 := publishDefinitionFixture(t, repo, owner, space.ID, batchWorkflowMigrationConfiguration())
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{
		Name: "工作项流程迁移", SpaceID: space.ID}, v1.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, editor.MemberID, "editor")
	must(t, err)

	nodeRecord, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{
		Title: "正在会签的交付", TypeID: "delivery",
		Values:          map[string]json.RawMessage{"evidence": json.RawMessage(`"之前已提交的验证记录"`)},
		RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "qa": {owner.MemberID, editor.MemberID}},
	}, "")
	must(t, err)
	oldFlow, err := repo.ActOnRecordNode(ctx, owner, project.ID, nodeRecord.ID, "intake", store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, owner, project.ID, nodeRecord.ID, "intake"), Attempt: 1, Action: "confirm",
	})
	must(t, err)
	oldFlow, err = repo.ActOnRecordNode(ctx, owner, project.ID, nodeRecord.ID, "review", store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, owner, project.ID, nodeRecord.ID, "review"), Attempt: 1, Action: "confirm",
	})
	must(t, err)
	if oldFlow.Status != "building" || len(workflowBatchAttempt(t, oldFlow, "review", 1).Votes) != 1 {
		t.Fatalf("source workflow did not reach a partially signed node: %+v", oldFlow)
	}

	statusRecord, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{Title: "状态流缺陷", TypeID: "issue"}, "")
	must(t, err)
	reviewing := "reviewing"
	statusRecord, err = updateRecordForTest(repo, ctx, owner, project.ID, statusRecord.ID, store.UpdateRecordInput{
		Revision: statusRecord.Revision, Status: &reviewing,
	})
	must(t, err)
	statusPeer, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{Title: "同组状态流缺陷", TypeID: "issue"}, "")
	must(t, err)
	statusPeer, err = updateRecordForTest(repo, ctx, owner, project.ID, statusPeer.ID, store.UpdateRecordInput{
		Revision: statusPeer.Revision, Status: &reviewing,
	})
	must(t, err)
	beforeAdoption, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	v2Config := v1.Configuration
	graph := v2Config.Workflows[0].NodeFlow
	graph.Nodes[1].ID, graph.Nodes[1].Name = "quality-review", "新版会签"
	graph.Nodes = append(graph.Nodes, store.ProjectWorkflowNode{
		ID: "validate-evidence", Name: "核对验证记录", Completion: "any", RoleIDs: []string{"lead"}, FormID: "evidence-form",
	})
	graph.Edges = []store.ProjectNodeEdge{{From: "intake", To: "validate-evidence"}, {From: "validate-evidence", To: "quality-review"}}
	statusWorkflow := &v2Config.Workflows[1]
	statusWorkflow.Statuses[1] = store.WorkflowStatus{ID: "validation", Name: "待验证", Category: "in_progress"}
	statusWorkflow.Transitions = []store.ProjectWorkflowTransition{{From: "open", To: "validation"}, {From: "validation", To: "closed"}}
	v2 := publishDefinitionFixture(t, repo, owner, space.ID, v2Config)
	adopted, err := publishDefinitionFixtureToProject(ctx, repo, owner, project.ID, beforeAdoption.Revision, v2.Revision)
	must(t, err)

	input := store.RecordWorkflowMigrationInput{
		ExpectedConfigRevision: adopted.Revision,
		Records: []store.RecordWorkflowMigrationRecordInput{
			{RecordID: nodeRecord.ID, ExpectedRevision: currentWorkItemRevision(t, repo, owner, project.ID, nodeRecord.ID), CompleteNodeIDs: []string{"validate-evidence"},
				NodeMappings: []store.RecordWorkflowMigrationNodeMapping{{SourceNodeID: "review", TargetNodeID: "quality-review"}}},
			{RecordID: statusRecord.ID, ExpectedRevision: currentWorkItemRevision(t, repo, owner, project.ID, statusRecord.ID)},
		},
	}
	_, err = previewWorkItemWorkflowMigration(repo, ctx, editor, project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	unmapped, err := previewWorkItemWorkflowMigration(repo, ctx, owner, project.ID, input)
	must(t, err)
	if !unmapped.CanApply || len(unmapped.Items) != 2 || len(unmapped.Groups) != 2 ||
		!slices.ContainsFunc(unmapped.Items[1].Issues, func(issue store.ConfigurationIssue) bool {
			return issue.Code == "workflow_migration_status_required"
		}) {
		t.Fatalf("batch preview failed to require an explicit missing status mapping: %+v", unmapped)
	}

	withPeer := input
	withPeer.Records = append(slices.Clone(input.Records), store.RecordWorkflowMigrationRecordInput{
		RecordID: statusPeer.ID, ExpectedRevision: currentWorkItemRevision(t, repo, owner, project.ID, statusPeer.ID),
	})
	grouped, err := previewWorkItemWorkflowMigration(repo, ctx, owner, project.ID, withPeer)
	must(t, err)
	statusGroupIndex := slices.IndexFunc(grouped.Groups, func(group store.RecordWorkflowMigrationGroup) bool {
		return group.Kind == "deleted_status" && group.SourceID == reviewing
	})
	if statusGroupIndex < 0 || !slices.Equal(grouped.Groups[statusGroupIndex].RecordIDs, []string{statusRecord.ID, statusPeer.ID}) {
		t.Fatalf("expected deleted status group to include both work items: %+v", grouped.Groups)
	}
	input.GroupMappings = []store.RecordWorkflowMigrationGroupMapping{{GroupID: grouped.Groups[statusGroupIndex].ID, TargetID: "validation"}}
	withPeer.GroupMappings = input.GroupMappings
	must(t, workItemServiceForTest(repo).SetRecordFollower(ctx, workItemActorForTest(editor), project.ID, statusRecord.ID, "", true))
	must(t, workItemServiceForTest(repo).SetRecordFollower(ctx, workItemActorForTest(editor), project.ID, nodeRecord.ID, "", true))
	grouped, err = previewWorkItemWorkflowMigration(repo, ctx, owner, project.ID, withPeer)
	must(t, err)
	if !grouped.CanApply || grouped.Items[1].TargetStatusID != "validation" || grouped.Items[2].TargetStatusID != "validation" {
		t.Fatalf("one group choice must apply to both work items: %+v", grouped)
	}
	preview, err := previewWorkItemWorkflowMigration(repo, ctx, owner, project.ID, input)
	must(t, err)
	verifyWorkflowBatchPreview(t, preview, v2.Revision)
	staleInput, staleHash := input, preview.PreviewHash
	staleInput.Records = slices.Clone(input.Records)
	updatedTitle := "手动更新过的状态流缺陷"
	edited, err := updateRecordForTest(repo, ctx, owner, project.ID, statusRecord.ID, store.UpdateRecordInput{
		Revision: statusRecord.Revision, Title: &updatedTitle,
	})
	must(t, err)
	input.Records[1].ExpectedRevision = currentWorkItemRevision(t, repo, owner, project.ID, statusRecord.ID)
	_, err = applyWorkItemWorkflowMigration(repo, ctx, owner, project.ID, input, preview.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_workflow_migration_preview")

	preview, err = previewWorkItemWorkflowMigration(repo, ctx, owner, project.ID, input)
	must(t, err)
	verifyWorkflowBatchPreview(t, preview, v2.Revision)
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT reject_batch_workflow_migration
		CHECK (event_type <> 'work_item.workflow_migrated' OR details->>'previousStatus' <> 'reviewing') NOT VALID`)
	must(t, err)
	_, auditFailure := applyWorkItemWorkflowMigration(repo, ctx, owner, project.ID, input, preview.PreviewHash)
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events DROP CONSTRAINT reject_batch_workflow_migration`)
	must(t, err)
	if auditFailure == nil {
		t.Fatal("forcing the second audit write to fail unexpectedly allowed migration")
	}
	rolledBack, err := repo.RecordNodeFlow(ctx, owner, project.ID, nodeRecord.ID)
	must(t, err)
	rolledBackStatus, err := readWorkItemRecord(repo, ctx, owner, project.ID, statusRecord.ID)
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
	partial, err := applyWorkItemWorkflowMigration(repo, ctx, owner, project.ID, staleInput, staleHash)
	must(t, err)
	if len(partial.Outcomes) != 2 || partial.Outcomes[0].Status != "migrated" || partial.Outcomes[1].Status != "skipped" ||
		len(partial.Outcomes[1].Issues) != 1 || partial.Outcomes[1].Issues[0].Code != "stale_revision" ||
		len(partial.Items) != 1 || partial.Items[0].Revision != oldFlow.Revision+1 ||
		string(partial.Items[0].Values["evidence"]) != `"之前已提交的验证记录"` {
		t.Fatalf("eligible work item did not migrate independently of the stale record: %+v", partial)
	}
	result, err := applyWorkItemWorkflowMigration(repo, ctx, owner, project.ID, input, preview.PreviewHash)
	must(t, err)
	if len(result.Outcomes) != 2 || result.Outcomes[0].Status != "skipped" || result.Outcomes[1].Status != "migrated" ||
		len(result.Items) != 1 || result.Items[0].Title != edited.Title || result.Items[0].Status != "validation" ||
		result.Items[0].Revision != edited.Revision+1 {
		t.Fatalf("second apply did not skip the migrated record and apply the newly previewed status: %+v", result)
	}
	inbox, err := notifications.MemberNotifications(ctx, openPlatformSubject(editor), notificationfixture.MemberNotificationQuery{})
	must(t, err)
	migrationNotice := func(recordID string) bool {
		return slices.ContainsFunc(inbox.Items, func(item notificationfixture.MemberNotification) bool {
			return item.RecordID == recordID && item.Kind == "followed_work_item" && item.EventType == "work_item.workflow_migrated"
		})
	}
	if len(inbox.Items) != 2 || !migrationNotice(statusRecord.ID) || !migrationNotice(nodeRecord.ID) {
		t.Fatalf("migration did not notify the follower of a real status change and an explicitly completed node: %+v", inbox)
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
	var publicEvent eventkit.SubscriptionEvent
	must(t, json.Unmarshal(publicBody, &publicEvent))
	if publicEvent.Resource.ID != nodeRecord.ID || publicEvent.Resource.Revision != oldFlow.Revision+1 ||
		len(publicEvent.Data) != 4 || string(publicEvent.Data["workflowId"]) != `"delivery-flow"` ||
		len(publicEvent.Data["nodeChanges"]) != 0 || len(publicEvent.Data["roleChanges"]) != 0 {
		t.Fatalf("customer event failed to project safe migration metadata: %s", publicBody)
	}
	verifyWorkflowBatchNodeHistory(t, repo, owner, editor, project.ID, nodeRecord.ID, v2.Revision)
	closed := "closed"
	end, err := updateRecordForTest(repo, ctx, owner, project.ID, statusRecord.ID, store.UpdateRecordInput{
		Revision: result.Items[0].Revision, Status: &closed,
	})
	must(t, err)
	if end.Status != closed {
		t.Fatalf("migrated status flow cannot continue correctly: %+v", end)
	}
}

func batchWorkflowMigrationConfiguration() store.ProjectDefinition {
	return store.ProjectDefinition{
		Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "delivery", Key: "delivery", Name: "交付事项", FieldBindings: []store.ProjectFieldBinding{{FieldID: "evidence"}},
				RoleIDs: []string{"lead", "qa"}, WorkflowIDs: []string{"delivery-flow"}, DefaultWorkflowID: "delivery-flow"},
			{ID: "issue", Key: "issue", Name: "缺陷", WorkflowIDs: []string{"issue-flow"}, DefaultWorkflowID: "issue-flow"},
		},
		Fields: []store.ProjectField{{ID: "evidence", Key: "evidence", Name: "验证记录", Kind: "text"}},
		Roles: []store.ProjectRoleDefinition{
			{ID: "lead", Key: "lead", Name: "负责人"},
			{ID: "qa", Key: "qa", Name: "验证人", Multiple: true},
		},
		Workflows: []store.ProjectWorkflow{
			{ID: "delivery-flow", Key: "delivery-flow", Name: "交付流程", InitialStatusID: "draft", Statuses: []store.WorkflowStatus{
				{ID: "draft", Name: "待开始", Category: "todo"}, {ID: "building", Name: "处理中", Category: "in_progress"},
				{ID: "released", Name: "已交付", Category: "done"},
			}, NodeFlow: &store.ProjectNodeFlow{
				StartNodeID: "intake", InProgressStatusID: "building", CompletedStatusID: "released",
				Nodes: []store.ProjectWorkflowNode{
					{ID: "intake", Name: "受理", Completion: "any", RoleIDs: []string{"lead"}},
					{ID: "review", Name: "会签", Completion: "all", RoleIDs: []string{"qa"}},
				},
				Edges: []store.ProjectNodeEdge{{From: "intake", To: "review"}},
			}},
			{ID: "issue-flow", Key: "issue-flow", Name: "缺陷流程", InitialStatusID: "open", Statuses: []store.WorkflowStatus{
				{ID: "open", Name: "待处理", Category: "todo"}, {ID: "reviewing", Name: "验证中", Category: "in_progress"},
				{ID: "closed", Name: "已关闭", Category: "done"},
			}, Transitions: []store.ProjectWorkflowTransition{{From: "open", To: "reviewing"}, {From: "reviewing", To: "closed"}}},
		},
		Forms: []store.ProjectForm{{ID: "evidence-form", Key: "evidence-form", Name: "验证记录表单", TypeID: "delivery",
			Context: "transition", Fields: []store.ProjectFormField{{FieldID: "evidence", Required: true}}}},
	}
}

func TestWorkflowMigrationGroupsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "流程分组空间")
	must(t, err)
	definition := batchWorkflowMigrationConfiguration()
	v1 := publishDefinitionFixture(t, repo, owner, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{
		Name: "流程分组项目", SpaceID: space.ID,
	}, v1.Revision)
	must(t, err)

	var records []store.RecordWorkflowMigrationRecordInput
	for _, title := range []string{"可以直接完成一", "可以直接完成二", "目标流程仍有评审", "显式选择已完成事项"} {
		record, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{
			Title: title, TypeID: "delivery", RoleAssignments: map[string][]string{
				"lead": {owner.MemberID}, "qa": {owner.MemberID},
			},
		}, "")
		must(t, err)
		flow, err := repo.ActOnRecordNode(ctx, owner, project.ID, record.ID, "intake", store.RecordNodeActionInput{
			Revision: nodeActionFixtureRevision(t, repo, owner, project.ID, record.ID, "intake"), Attempt: 1, Action: "confirm",
		})
		must(t, err)
		if len(records) == 3 {
			flow, err = repo.ActOnRecordNode(ctx, owner, project.ID, record.ID, "review", store.RecordNodeActionInput{
				Revision: nodeActionFixtureRevision(t, repo, owner, project.ID, record.ID, "review"), Attempt: 1, Action: "confirm",
			})
			must(t, err)
			if flow.Status != "released" {
				t.Fatalf("completed fixture did not finish: %+v", flow)
			}
		}
		records = append(records, store.RecordWorkflowMigrationRecordInput{RecordID: record.ID, ExpectedRevision: currentWorkItemRevision(t, repo, owner, project.ID, record.ID)})
	}

	graph := definition.Workflows[0].NodeFlow
	graph.Nodes, graph.Edges = graph.Nodes[:1], nil
	definition.Types[0].RoleIDs = []string{"lead"}
	v2, err := publishProjectDefinition(ctx, repo, owner, project.ID, definition)
	must(t, err)
	input := store.RecordWorkflowMigrationInput{
		ExpectedConfigRevision: v2.Revision,
		Records:                []store.RecordWorkflowMigrationRecordInput{records[0], records[1], records[3]},
	}
	withGroupChoices := func(plan store.RecordWorkflowMigrationPreview) []store.RecordWorkflowMigrationGroupMapping {
		t.Helper()
		if len(plan.Groups) != 2 {
			t.Fatalf("expected one deleted node group and one role group: %+v", plan.Groups)
		}
		var choices []store.RecordWorkflowMigrationGroupMapping
		for _, group := range plan.Groups {
			switch group.Kind {
			case "deleted_node":
				if group.SourceID != "review" || !group.CanComplete {
					t.Fatalf("missing direct completion choice for deleted node: %+v", group)
				}
				choices = append(choices, store.RecordWorkflowMigrationGroupMapping{GroupID: group.ID, Complete: true})
			case "role":
				if group.SourceID != "qa" || group.CanComplete || len(group.Targets) != 1 || group.Targets[0].ID != "lead" {
					t.Fatalf("missing replacement role for the removed assignment: %+v", group)
				}
				choices = append(choices, store.RecordWorkflowMigrationGroupMapping{GroupID: group.ID, TargetID: "lead"})
			default:
				t.Fatalf("unexpected group: %+v", group)
			}
		}
		return choices
	}
	preview, err := previewWorkItemWorkflowMigration(repo, ctx, owner, project.ID, input)
	must(t, err)
	if preview.CanApply {
		t.Fatalf("preview did not require shared choices: %+v", preview)
	}
	input.GroupMappings = withGroupChoices(preview)
	preview, err = previewWorkItemWorkflowMigration(repo, ctx, owner, project.ID, input)
	must(t, err)
	if !preview.CanApply {
		t.Fatalf("shared role mapping and removed segment completion should be viable: %+v", preview)
	}
	result, err := applyWorkItemWorkflowMigration(repo, ctx, owner, project.ID, input, preview.PreviewHash)
	must(t, err)
	if len(result.Items) != 3 {
		t.Fatalf("manual selection should include completed records: %+v", result)
	}
	for _, item := range result.Items {
		if item.Status != "released" || !slices.Equal(item.RoleAssignments["lead"], []string{owner.MemberID}) || len(item.RoleAssignments["qa"]) != 0 {
			t.Fatalf("shared choices were not applied to each eligible item: %+v", item)
		}
	}

	graph.Nodes = append(graph.Nodes, store.ProjectWorkflowNode{
		ID: "new-review", Name: "新增评审", Completion: "any", RoleIDs: []string{"lead"},
		Conclusion: &store.ProjectNodeConclusion{
			Comment: store.NodeConclusionCommentNone,
			Options: []store.ProjectNodeConclusionOption{
				{ID: "pass", Name: "通过", Outcome: store.NodeConclusionPassed},
				{ID: "fail", Name: "未通过", Outcome: store.NodeConclusionFailed},
			},
			RequirePass: true,
		},
	})
	graph.Edges = []store.ProjectNodeEdge{{From: "intake", To: "new-review"}}
	v3, err := publishProjectDefinition(ctx, repo, owner, project.ID, definition)
	must(t, err)
	input = store.RecordWorkflowMigrationInput{ExpectedConfigRevision: v3.Revision, Records: records[2:3]}
	preview, err = previewWorkItemWorkflowMigration(repo, ctx, owner, project.ID, input)
	must(t, err)
	input.GroupMappings = withGroupChoices(preview)
	for _, check := range []struct {
		complete []string
		code     string
	}{
		{nil, "workflow_migration_group_completion_blocked"},
		{[]string{"new-review"}, "workflow_migration_node_conclusion_required"},
	} {
		input.Records[0].CompleteNodeIDs = check.complete
		preview, err = previewWorkItemWorkflowMigration(repo, ctx, owner, project.ID, input)
		must(t, err)
		if preview.CanApply || len(preview.Items[0].Issues) != 1 || preview.Items[0].Issues[0].Code != check.code {
			t.Fatalf("completion bypassed the target review requirement: %+v", preview)
		}
	}
}

func verifyWorkflowBatchPreview(t *testing.T, preview store.RecordWorkflowMigrationPreview, version int64) {
	t.Helper()
	if !preview.CanApply || len(preview.PreviewHash) != 64*(1+len(preview.Items)) ||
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
	if len(prior.Votes) != 1 || prior.Votes[0].MemberID != owner.MemberID ||
		!prior.ArchivedByWorkflowMigration || prior.InvalidatedAt == nil || current.MigratedFrom == nil ||
		current.MigratedFrom.NodeID != "review" || len(current.Votes) != 0 ||
		carried.MigratedFrom == nil || carried.MigratedFrom.Attempt != 1 || len(carried.Votes) != 0 {
		t.Fatalf("old approvals or new attempt provenance are incorrect: %+v", flow)
	}
	flow, err = repo.ActOnRecordNode(ctx, editor, projectID, recordID, current.NodeID, store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, editor, projectID, recordID, current.NodeID), Attempt: current.Attempt, Action: "confirm",
	})
	must(t, err)
	if flow.Status != "building" {
		t.Fatalf("historical partial confirmation counted toward the new quorum: %+v", flow)
	}
	flow, err = repo.ActOnRecordNode(ctx, owner, projectID, recordID, current.NodeID, store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, owner, projectID, recordID, current.NodeID), Attempt: current.Attempt, Action: "confirm",
	})
	must(t, err)
	if flow.Status != "released" || len(workflowBatchAttempt(t, flow, current.NodeID, current.Attempt).Votes) != 2 {
		t.Fatalf("new node flow cannot complete normally: %+v", flow)
	}
}

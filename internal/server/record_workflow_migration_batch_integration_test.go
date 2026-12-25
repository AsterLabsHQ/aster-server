package server_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordWorkflowMigrationBatchOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "批量流程升级空间")
	must(t, err)
	v2Config := projectfixture.BatchWorkflowMigrationDefinition()
	v1 := publishAPITestTemplate(t, world, owner, space.ID, v2Config)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{
		Name: "工作项流程迁移", SpaceID: space.ID}, v1)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, editor.MemberID, "editor")
	must(t, err)

	nodeRecord, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{
		Title: "正在会签的交付", TypeID: "delivery",
		Values:          map[string]json.RawMessage{"evidence": json.RawMessage(`"之前已提交的验证记录"`)},
		RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "qa": {owner.MemberID, editor.MemberID}},
	}, "")
	must(t, err)
	oldFlow, err := world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), project.ID, nodeRecord.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: batchNodeActionFixtureRevision(t, world, owner, project.ID, nodeRecord.ID, "intake"), Attempt: 1, Action: "confirm",
	})
	must(t, err)
	oldFlow, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), project.ID, nodeRecord.ID, "review", workitemmodel.RecordNodeActionInput{
		Revision: batchNodeActionFixtureRevision(t, world, owner, project.ID, nodeRecord.ID, "review"), Attempt: 1, Action: "confirm",
	})
	must(t, err)
	if oldFlow.Status != "building" || len(workflowBatchAttempt(t, oldFlow, "review", 1).Votes) != 1 {
		t.Fatalf("source workflow did not reach a partially signed node: %+v", oldFlow)
	}

	statusRecord, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{Title: "状态流缺陷", TypeID: "issue"}, "")
	must(t, err)
	reviewing := "reviewing"
	statusRecord, err = updateAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, statusRecord.ID, workitemtx.UpdateRecordTxInput{
		Revision: statusRecord.Revision, Status: &reviewing,
	})
	must(t, err)
	statusPeer, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{Title: "同组状态流缺陷", TypeID: "issue"}, "")
	must(t, err)
	statusPeer, err = updateAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, statusPeer.ID, workitemtx.UpdateRecordTxInput{
		Revision: statusPeer.Revision, Status: &reviewing,
	})
	must(t, err)
	beforeAdoption, err := world.Definition.Config(ctx, definitionActorForAPITest(t, owner), project.ID)
	must(t, err)
	graph := v2Config.Workflows[0].NodeFlow
	graph.Nodes[1].ID, graph.Nodes[1].Name = "quality-review", "新版会签"
	graph.Nodes = append(graph.Nodes, configmodel.ProjectWorkflowNode{
		ID: "validate-evidence", Name: "核对验证记录", Completion: "any", RoleIDs: []string{"lead"}, FormID: "evidence-form",
	})
	graph.Edges = []configmodel.ProjectNodeEdge{{From: "intake", To: "validate-evidence"}, {From: "validate-evidence", To: "quality-review"}}
	statusWorkflow := &v2Config.Workflows[1]
	statusWorkflow.Statuses[1] = configmodel.WorkflowStatus{ID: "validation", Name: "待验证", Category: "in_progress"}
	statusWorkflow.Transitions = []configmodel.ProjectWorkflowTransition{{From: "open", To: "validation"}, {From: "validation", To: "closed"}}
	v2 := publishAPITestTemplate(t, world, owner, space.ID, v2Config)
	adopted, err := publishViewFixtureTemplateToProject(t, ctx, world, owner, project.ID, v2)
	must(t, err)

	input := workitemmodel.RecordWorkflowMigrationInput{
		ExpectedConfigRevision: adopted.Revision,
		Records: []workitemmodel.RecordWorkflowMigrationRecordInput{
			{RecordID: nodeRecord.ID, ExpectedRevision: currentWorkItemRevision(t, world, owner, project.ID, nodeRecord.ID), CompleteNodeIDs: []string{"validate-evidence"},
				NodeMappings: []workitemmodel.RecordWorkflowMigrationNodeMapping{{SourceNodeID: "review", TargetNodeID: "quality-review"}}},
			{RecordID: statusRecord.ID, ExpectedRevision: currentWorkItemRevision(t, world, owner, project.ID, statusRecord.ID)},
		},
	}
	_, err = world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, editor), project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	unmapped, err := world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, input)
	must(t, err)
	if !unmapped.CanApply || len(unmapped.Items) != 2 || len(unmapped.Groups) != 2 ||
		!slices.ContainsFunc(unmapped.Items[1].Issues, func(issue configmodel.ConfigurationIssue) bool {
			return issue.Code == "workflow_migration_status_required"
		}) {
		t.Fatalf("batch preview failed to require an explicit missing status mapping: %+v", unmapped)
	}

	withPeer := input
	withPeer.Records = append(slices.Clone(input.Records), workitemmodel.RecordWorkflowMigrationRecordInput{
		RecordID: statusPeer.ID, ExpectedRevision: currentWorkItemRevision(t, world, owner, project.ID, statusPeer.ID),
	})
	grouped, err := world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, withPeer)
	must(t, err)
	statusGroupIndex := slices.IndexFunc(grouped.Groups, func(group workitemmodel.RecordWorkflowMigrationGroup) bool {
		return group.Kind == "deleted_status" && group.SourceID == reviewing
	})
	if statusGroupIndex < 0 || !slices.Equal(grouped.Groups[statusGroupIndex].RecordIDs, []string{statusRecord.ID, statusPeer.ID}) {
		t.Fatalf("expected deleted status group to include both work items: %+v", grouped.Groups)
	}
	input.GroupMappings = []workitemmodel.RecordWorkflowMigrationGroupMapping{{GroupID: grouped.Groups[statusGroupIndex].ID, TargetID: "validation"}}
	withPeer.GroupMappings = input.GroupMappings
	must(t, world.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, editor), project.ID, statusRecord.ID, "", true))
	must(t, world.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, editor), project.ID, nodeRecord.ID, "", true))
	grouped, err = world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, withPeer)
	must(t, err)
	if !grouped.CanApply || grouped.Items[1].TargetStatusID != "validation" || grouped.Items[2].TargetStatusID != "validation" {
		t.Fatalf("one group choice must apply to both work items: %+v", grouped)
	}
	preview, err := world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, input)
	must(t, err)
	verifyWorkflowBatchPreview(t, preview)
	staleInput, staleHash := input, preview.PreviewHash
	staleInput.Records = slices.Clone(input.Records)
	updatedTitle := "手动更新过的状态流缺陷"
	edited, err := updateAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, statusRecord.ID, workitemtx.UpdateRecordTxInput{
		Revision: statusRecord.Revision, Title: &updatedTitle,
	})
	must(t, err)
	input.Records[1].ExpectedRevision = currentWorkItemRevision(t, world, owner, project.ID, statusRecord.ID)
	_, err = world.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, input, preview.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_workflow_migration_preview")

	preview, err = world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, input)
	must(t, err)
	verifyWorkflowBatchPreview(t, preview)
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT reject_batch_workflow_migration
		CHECK (event_type <> 'work_item.workflow_migrated' OR details->>'previousStatus' <> 'reviewing') NOT VALID`)
	must(t, err)
	_, auditFailure := world.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, input, preview.PreviewHash)
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events DROP CONSTRAINT reject_batch_workflow_migration`)
	must(t, err)
	if auditFailure == nil {
		t.Fatal("forcing the second audit write to fail unexpectedly allowed migration")
	}
	rolledBack, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, owner), project.ID, nodeRecord.ID)
	must(t, err)
	rolledBackStatus, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), project.ID, statusRecord.ID)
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
	partial, err := world.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, staleInput, staleHash)
	must(t, err)
	if len(partial.Outcomes) != 2 || partial.Outcomes[0].Status != "migrated" || partial.Outcomes[1].Status != "skipped" ||
		len(partial.Outcomes[1].Issues) != 1 || partial.Outcomes[1].Issues[0].Code != "stale_revision" ||
		len(partial.Items) != 1 || partial.Items[0].Revision != oldFlow.Revision+1 ||
		string(partial.Items[0].Values["evidence"]) != `"之前已提交的验证记录"` {
		t.Fatalf("eligible work item did not migrate independently of the stale record: %+v", partial)
	}
	result, err := world.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, input, preview.PreviewHash)
	must(t, err)
	if len(result.Outcomes) != 2 || result.Outcomes[0].Status != "skipped" || result.Outcomes[1].Status != "migrated" ||
		len(result.Items) != 1 || result.Items[0].Title != edited.Title || result.Items[0].Status != "validation" ||
		result.Items[0].Revision != edited.Revision+1 {
		t.Fatalf("second apply did not skip the migrated record and apply the newly previewed status: %+v", result)
	}
	inbox, err := world.Notifications.MemberNotifications(ctx, identityTestSubject(t, editor), notificationbiz.MemberNotificationQuery{Kind: "followed_work_item"})
	must(t, err)
	migrationNotice := func(recordID string) bool {
		return slices.ContainsFunc(inbox.Items, func(item notificationbiz.MemberNotification) bool {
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
	var publicEvent eventmodel.SubscriptionEvent
	must(t, json.Unmarshal(publicBody, &publicEvent))
	if publicEvent.Resource.ID != nodeRecord.ID || publicEvent.Resource.Revision != oldFlow.Revision+1 ||
		len(publicEvent.Data) != 4 || string(publicEvent.Data["workflowId"]) != `"delivery-flow"` ||
		len(publicEvent.Data["nodeChanges"]) != 0 || len(publicEvent.Data["roleChanges"]) != 0 {
		t.Fatalf("customer event failed to project safe migration metadata: %s", publicBody)
	}
	verifyWorkflowBatchNodeHistory(t, world, owner, editor, project.ID, nodeRecord.ID)
	closed := "closed"
	end, err := updateAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, statusRecord.ID, workitemtx.UpdateRecordTxInput{
		Revision: result.Items[0].Revision, Status: &closed,
	})
	must(t, err)
	if end.Status != closed {
		t.Fatalf("migrated status flow cannot continue correctly: %+v", end)
	}
}

func TestWorkflowMigrationGroupsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "流程分组空间")
	must(t, err)
	definition := projectfixture.BatchWorkflowMigrationDefinition()
	v1 := publishAPITestTemplate(t, world, owner, space.ID, definition)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{
		Name: "流程分组项目", SpaceID: space.ID,
	}, v1)
	must(t, err)

	var records []workitemmodel.RecordWorkflowMigrationRecordInput
	for _, title := range []string{"可以直接完成一", "可以直接完成二", "目标流程仍有评审", "显式选择已完成事项"} {
		record, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{
			Title: title, TypeID: "delivery", RoleAssignments: map[string][]string{
				"lead": {owner.MemberID}, "qa": {owner.MemberID},
			},
		}, "")
		must(t, err)
		flow, err := world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), project.ID, record.ID, "intake", workitemmodel.RecordNodeActionInput{
			Revision: batchNodeActionFixtureRevision(t, world, owner, project.ID, record.ID, "intake"), Attempt: 1, Action: "confirm",
		})
		must(t, err)
		if len(records) == 3 {
			flow, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), project.ID, record.ID, "review", workitemmodel.RecordNodeActionInput{
				Revision: batchNodeActionFixtureRevision(t, world, owner, project.ID, record.ID, "review"), Attempt: 1, Action: "confirm",
			})
			must(t, err)
			if flow.Status != "released" {
				t.Fatalf("completed fixture did not finish: %+v", flow)
			}
		}
		records = append(records, workitemmodel.RecordWorkflowMigrationRecordInput{RecordID: record.ID, ExpectedRevision: currentWorkItemRevision(t, world, owner, project.ID, record.ID)})
	}

	graph := definition.Workflows[0].NodeFlow
	graph.Nodes, graph.Edges = graph.Nodes[:1], nil
	definition.Types[0].RoleIDs = []string{"lead"}
	v2, err := publishAPITestDefinition(ctx, world.Definition, definitionActorForAPITest(t, owner), project.ID, definition)
	must(t, err)
	input := workitemmodel.RecordWorkflowMigrationInput{
		ExpectedConfigRevision: v2.Revision,
		Records:                []workitemmodel.RecordWorkflowMigrationRecordInput{records[0], records[1], records[3]},
	}
	withGroupChoices := func(plan workitemmodel.RecordWorkflowMigrationPreview) []workitemmodel.RecordWorkflowMigrationGroupMapping {
		t.Helper()
		if len(plan.Groups) != 2 {
			t.Fatalf("expected one deleted node group and one role group: %+v", plan.Groups)
		}
		var choices []workitemmodel.RecordWorkflowMigrationGroupMapping
		for _, group := range plan.Groups {
			switch group.Kind {
			case "deleted_node":
				if group.SourceID != "review" || !group.CanComplete {
					t.Fatalf("missing direct completion choice for deleted node: %+v", group)
				}
				choices = append(choices, workitemmodel.RecordWorkflowMigrationGroupMapping{GroupID: group.ID, Complete: true})
			case "role":
				if group.SourceID != "qa" || group.CanComplete || len(group.Targets) != 1 || group.Targets[0].ID != "lead" {
					t.Fatalf("missing replacement role for the removed assignment: %+v", group)
				}
				choices = append(choices, workitemmodel.RecordWorkflowMigrationGroupMapping{GroupID: group.ID, TargetID: "lead"})
			default:
				t.Fatalf("unexpected group: %+v", group)
			}
		}
		return choices
	}
	preview, err := world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, input)
	must(t, err)
	if preview.CanApply {
		t.Fatalf("preview did not require shared choices: %+v", preview)
	}
	input.GroupMappings = withGroupChoices(preview)
	preview, err = world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, input)
	must(t, err)
	if !preview.CanApply {
		t.Fatalf("shared role mapping and removed segment completion should be viable: %+v", preview)
	}
	result, err := world.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, input, preview.PreviewHash)
	must(t, err)
	if len(result.Items) != 3 {
		t.Fatalf("manual selection should include completed records: %+v", result)
	}
	for _, item := range result.Items {
		if item.Status != "released" || !slices.Equal(item.RoleAssignments["lead"], []string{owner.MemberID}) || len(item.RoleAssignments["qa"]) != 0 {
			t.Fatalf("shared choices were not applied to each eligible item: %+v", item)
		}
	}

	graph.Nodes = append(graph.Nodes, configmodel.ProjectWorkflowNode{
		ID: "new-review", Name: "新增评审", Completion: "any", RoleIDs: []string{"lead"},
		Conclusion: &configmodel.ProjectNodeConclusion{
			Comment: workitemmodel.NodeConclusionCommentNone,
			Options: []configmodel.ProjectNodeConclusionOption{
				{ID: "pass", Name: "通过", Outcome: configmodel.NodeConclusionPassed},
				{ID: "fail", Name: "未通过", Outcome: configmodel.NodeConclusionFailed},
			},
			RequirePass: true,
		},
	})
	graph.Edges = []configmodel.ProjectNodeEdge{{From: "intake", To: "new-review"}}
	v3, err := publishAPITestDefinition(ctx, world.Definition, definitionActorForAPITest(t, owner), project.ID, definition)
	must(t, err)
	input = workitemmodel.RecordWorkflowMigrationInput{ExpectedConfigRevision: v3.Revision, Records: records[2:3]}
	preview, err = world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, input)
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
		preview, err = world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, input)
		must(t, err)
		if preview.CanApply || len(preview.Items[0].Issues) != 1 || preview.Items[0].Issues[0].Code != check.code {
			t.Fatalf("completion bypassed the target review requirement: %+v", preview)
		}
	}
}

func verifyWorkflowBatchPreview(t *testing.T, preview workitemmodel.RecordWorkflowMigrationPreview) {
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
		if !slices.ContainsFunc(preview.Items[0].NodeChanges, func(change workitemmodel.RecordWorkflowMigrationNodeChange) bool {
			return change.TargetNodeID == expected.id && change.State == expected.state && change.Disposition == expected.disposition
		}) {
			t.Fatalf("preview lacks expected node migration %+v: %+v", expected, preview.Items[0].NodeChanges)
		}
	}
}

func verifyWorkflowBatchNodeHistory(t *testing.T, world *projectfixture.World, owner, editor testworld.Actor, projectID, recordID string) {
	t.Helper()
	ctx := t.Context()
	flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, owner), projectID, recordID)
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
	flow, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, editor), projectID, recordID, current.NodeID, workitemmodel.RecordNodeActionInput{
		Revision: batchNodeActionFixtureRevision(t, world, editor, projectID, recordID, current.NodeID), Attempt: current.Attempt, Action: "confirm",
	})
	must(t, err)
	if flow.Status != "building" {
		t.Fatalf("historical partial confirmation counted toward the new quorum: %+v", flow)
	}
	flow, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), projectID, recordID, current.NodeID, workitemmodel.RecordNodeActionInput{
		Revision: batchNodeActionFixtureRevision(t, world, owner, projectID, recordID, current.NodeID), Attempt: current.Attempt, Action: "confirm",
	})
	must(t, err)
	if flow.Status != "released" || len(workflowBatchAttempt(t, flow, current.NodeID, current.Attempt).Votes) != 2 {
		t.Fatalf("new node flow cannot complete normally: %+v", flow)
	}
}

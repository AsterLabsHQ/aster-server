package server_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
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
	var eventRevision int64
	must(t, db.QueryRowContext(ctx, `SELECT customer_payload,(payload #>> '{resource,revision}')::bigint FROM event_outbox
		WHERE tenant_id=$1 AND project_id=$2 AND event_type='work_item.workflow_migrated'
		AND payload #>> '{resource,id}'=$3`, owner.TenantID, project.ID, nodeRecord.ID).Scan(&publicBody, &eventRevision))
	var publicEvent eventmodel.SubscriptionEvent
	must(t, json.Unmarshal(publicBody, &publicEvent))
	if publicEvent.Resource.ID != nodeRecord.ID || publicEvent.Resource.Revision != 0 || eventRevision != oldFlow.Revision+1 ||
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

func typeChangeTestDefinition() configmodel.ProjectDefinition {
	one := 1
	return configmodel.ProjectDefinition{
		Revision: 1,
		Roles: []configmodel.ProjectRoleDefinition{
			{ID: "lead", Key: "lead", Name: "负责人", Multiple: false},
			{ID: "qa", Key: "qa", Name: "测试", Multiple: true},
			{ID: "pm", Key: "pm", Name: "产品", Multiple: false},
		},
		Fields: []configmodel.ProjectField{
			{ID: "note", Key: "summary_note", Name: "说明", Kind: "text"},
			{ID: "bug_severity", Key: "severity", Name: "严重程度", Kind: "select", Options: []configmodel.Option{
				{ID: "p0", Label: "紧急"}, {ID: "p1", Label: "高"}, {ID: "orphan", Label: "仅缺陷"},
			}},
			{ID: "req_priority", Key: "priority", Name: "优先级", Kind: "select", Options: []configmodel.Option{
				{ID: "p0", Label: "紧急"}, {ID: "high", Label: "高"}, {ID: "low", Label: "低"},
			}},
			{ID: "bug_labels", Key: "labels", Name: "标签", Kind: "multi_select", Options: []configmodel.Option{
				{ID: "a", Label: "前端"}, {ID: "b", Label: "后端"}, {ID: "c", Label: "仅缺陷"},
			}},
			{ID: "req_labels", Key: "req_labels", Name: "需求标签", Kind: "multi_select", Options: []configmodel.Option{
				{ID: "a", Label: "前端"}, {ID: "be", Label: "后端"},
			}},
			{ID: "bug_extra", Key: "bug_extra", Name: "附加信息", Kind: "text"},
			{ID: "req_mapped", Key: "req_mapped", Name: "映射信息", Kind: "text"},
			{ID: "bug_only", Key: "bug_only", Name: "仅缺陷字段", Kind: "text"},
			{ID: "req_required", Key: "req_required", Name: "验收标准", Kind: "text"},
		},
		Workflows: []configmodel.ProjectWorkflow{
			{
				ID: "bug-flow", Key: "bug-flow", Name: "缺陷流程", InitialStatusID: "open",
				Statuses: []configmodel.WorkflowStatus{
					{ID: "open", Name: "新建", Category: "todo"},
					{ID: "in_progress", Name: "处理中", Category: "in_progress"},
					{ID: "closed", Name: "已关闭", Category: "done"},
				},
				Transitions: []configmodel.ProjectWorkflowTransition{
					{From: "open", To: "in_progress"},
					{From: "in_progress", To: "closed"},
				},
			},
			{
				ID: "req-flow", Key: "req-flow", Name: "需求流程", InitialStatusID: "open",
				Statuses: []configmodel.WorkflowStatus{
					{ID: "open", Name: "待规划", Category: "todo"},
					{ID: "designing", Name: "设计中", Category: "in_progress"},
					{ID: "done", Name: "已完成", Category: "done"},
				},
				Transitions: []configmodel.ProjectWorkflowTransition{
					{From: "open", To: "designing"},
					{From: "designing", To: "done"},
				},
			},
			{
				ID: "delivery-flow", Key: "delivery-flow", Name: "节点交付流程", InitialStatusID: "queued",
				Statuses: []configmodel.WorkflowStatus{
					{ID: "queued", Name: "排队", Category: "todo"},
					{ID: "building", Name: "交付中", Category: "in_progress"},
					{ID: "released", Name: "已发布", Category: "done"},
				},
				NodeFlow: &configmodel.ProjectNodeFlow{
					StartNodeID: "intake", InProgressStatusID: "building", CompletedStatusID: "released",
					Nodes: []configmodel.ProjectWorkflowNode{
						{ID: "intake", Name: "受理", Completion: "any", RoleIDs: []string{"lead"}},
						{ID: "review", Name: "验收", Completion: "any", RoleIDs: []string{"lead"}},
					},
					Edges: []configmodel.ProjectNodeEdge{{From: "intake", To: "review"}},
				},
			},
		},
		Types: []configmodel.ProjectWorkItemType{
			{
				ID: "bug", Key: "bug", Name: "缺陷",
				RoleIDs: []string{"lead", "qa"}, WorkflowIDs: []string{"bug-flow"}, DefaultWorkflowID: "bug-flow",
				FieldBindings: []configmodel.ProjectFieldBinding{
					{FieldID: "note"},
					{FieldID: "bug_severity"},
					{FieldID: "bug_labels"},
					{FieldID: "bug_extra"},
					{FieldID: "bug_only"},
				},
			},
			{
				ID: "requirement", Key: "requirement", Name: "需求",
				RoleIDs: []string{"lead", "pm"}, WorkflowIDs: []string{"req-flow"}, DefaultWorkflowID: "req-flow",
				FieldBindings: []configmodel.ProjectFieldBinding{
					{FieldID: "note"},
					{FieldID: "req_priority"},
					{FieldID: "req_labels"},
					{FieldID: "req_mapped"},
					{FieldID: "req_required", Required: true},
				},
			},
			{
				ID: "delivery", Key: "delivery", Name: "交付项",
				RoleIDs: []string{"lead"}, WorkflowIDs: []string{"delivery-flow"}, DefaultWorkflowID: "delivery-flow",
				FieldBindings: []configmodel.ProjectFieldBinding{
					{FieldID: "note"},
				},
			},
			{
				ID: "epic", Key: "epic", Name: "史诗",
				WorkflowIDs: []string{"req-flow"}, DefaultWorkflowID: "req-flow",
			},
			{
				ID: "retired", Key: "retired", Name: "已停用类型", Disabled: true,
				WorkflowIDs: []string{"req-flow"}, DefaultWorkflowID: "req-flow",
			},
			{
				ID: "task", Key: "task", Name: "任务", IsTask: true,
				WorkflowIDs: []string{"bug-flow"}, DefaultWorkflowID: "bug-flow",
			},
		},
		Relations: []configmodel.Relation{
			{ID: "bug_epic", Name: "所属史诗", ReverseName: "包含缺陷", SourceTypeID: "bug", TargetTypeID: "epic"},
			{ID: "req_epic", Name: "所属史诗", ReverseName: "包含需求", SourceTypeID: "requirement", TargetTypeID: "epic"},
			{ID: "epic_bug", Name: "关联工作项", ReverseName: "被关联", SourceTypeID: "epic", TargetTypeID: "bug"},
			{ID: "epic_req", Name: "关联工作项", ReverseName: "被关联", SourceTypeID: "epic", TargetTypeID: "requirement"},
			{ID: "bug_only_rel", Name: "仅缺陷关联", ReverseName: "缺陷来源", SourceTypeID: "bug", TargetTypeID: "epic"},
			{ID: "bug_limited", Name: "限量关联", ReverseName: "限量反向", SourceTypeID: "bug", TargetTypeID: "epic"},
			{ID: "req_limited", Name: "限量关联", ReverseName: "限量反向", SourceTypeID: "requirement", TargetTypeID: "epic", SourceMax: &one},
		},
	}
}

func TestRecordTypeChangeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	viewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "类型变更空间")
	must(t, err)
	release := publishAPITestTemplate(t, world, owner, space.ID, typeChangeTestDefinition())
	project, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{
		Name: "类型变更项目", SpaceID: space.ID,
	}, release)
	must(t, err)
	numbered, err := world.Definition.Config(ctx, definitionActorForAPITest(t, owner), project.ID)
	must(t, err)
	numbered.RecordNumberSeries = []configmodel.RecordNumberSeries{{ID: "bug-seq", Prefix: "BUG", TypeIDs: []string{"bug"}}}
	_, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, owner), project.ID, projectContent(numbered))
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, viewer.MemberID, "viewer")
	must(t, err)

	ownerActor := workItemActorForAPITest(t, owner)
	editorActor := workItemActorForAPITest(t, editor)
	viewerActor := workItemActorForAPITest(t, viewer)

	// Create bug with kept, mapped, dropped, option-matched fields, roles, comment, follower, and links in both directions.
	bug, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "登录后列表闪烁",
		Values: map[string]json.RawMessage{
			"note":         json.RawMessage(`"保留说明"`),
			"bug_severity": json.RawMessage(`"p1"`),
			"bug_labels":   json.RawMessage(`["a","b","c"]`),
			"bug_extra":    json.RawMessage(`"显式映射内容"`),
			"bug_only":     json.RawMessage(`"即将丢弃"`),
		},
		RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "qa": {editor.MemberID}},
	}, "")
	must(t, err)
	if bug.DisplayCode != "BUG-1" {
		t.Fatalf("expected BUG-1 display code, got %q", bug.DisplayCode)
	}
	comment, err := world.WorkItems.CreateRecordComment(ctx, ownerActor, project.ID, bug.ID, workitembiz.CreateRecordCommentInput{Body: "重要讨论记录"}, "")
	must(t, err)
	must(t, world.WorkItems.SetRecordFollower(ctx, editorActor, project.ID, bug.ID, editor.MemberID, true))

	epic1, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "epic", Title: "史诗一"}, "")
	must(t, err)
	epic2, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "epic", Title: "史诗二"}, "")
	must(t, err)
	for _, edge := range []workitembiz.CreateLinkInput{
		{RelationID: "bug_epic", SourceID: bug.ID, TargetID: epic1.ID},
		{RelationID: "epic_bug", SourceID: epic1.ID, TargetID: bug.ID},
		{RelationID: "bug_only_rel", SourceID: bug.ID, TargetID: epic1.ID},
		{RelationID: "bug_limited", SourceID: bug.ID, TargetID: epic1.ID},
		{RelationID: "bug_limited", SourceID: bug.ID, TargetID: epic2.ID},
	} {
		_, err = world.WorkItems.CreateLink(ctx, ownerActor, project.ID, edge)
		must(t, err)
	}

	// Capabilities and detail form expose changeType for admin/editor, not viewer.
	caps, err := world.WorkItems.RecordCapabilities(ctx, editorActor, project.ID, []string{bug.ID})
	must(t, err)
	if !slices.Contains(caps.Items[0].Actions, workitembiz.RecordCapabilityChangeType) {
		t.Fatalf("editor capabilities missing changeType: %+v", caps.Items[0].Actions)
	}
	detailForm, err := world.WorkItems.RecordDetailForm(ctx, editorActor, project.ID, bug.ID)
	must(t, err)
	if !slices.Contains(detailForm.LifecycleActions, workitembiz.RecordCapabilityChangeType) {
		t.Fatalf("detail form missing changeType: %+v", detailForm.LifecycleActions)
	}
	viewerCaps, err := world.WorkItems.RecordCapabilities(ctx, viewerActor, project.ID, []string{bug.ID})
	must(t, err)
	if slices.Contains(viewerCaps.Items[0].Actions, workitembiz.RecordCapabilityChangeType) {
		t.Fatalf("viewer capabilities unexpectedly include changeType: %+v", viewerCaps.Items[0].Actions)
	}

	// Preview without required field blocks with missingFieldIds and reports field/link dispositions.
	rev := currentWorkItemRevision(t, world, owner, project.ID, bug.ID)
	mappings := []workitembiz.RecordTypeChangeFieldMapping{
		{SourceFieldID: "bug_severity", TargetFieldID: "req_priority"},
		{SourceFieldID: "bug_labels", TargetFieldID: "req_labels"},
		{SourceFieldID: "bug_extra", TargetFieldID: "req_mapped"},
	}
	blockedPreview, err := world.WorkItems.PreviewRecordTypeChange(ctx, ownerActor, project.ID, bug.ID, workitembiz.RecordTypeChangeInput{
		TargetTypeID: "requirement", FieldMappings: mappings, ExpectedRevision: rev,
	})
	must(t, err)
	if blockedPreview.Action != "blocked" || !slices.Equal(blockedPreview.MissingFieldIDs, []string{"req_required"}) ||
		blockedPreview.TargetWorkflowID != "req-flow" || blockedPreview.TargetStatusID != "open" ||
		len(blockedPreview.Issues) != 1 || blockedPreview.Issues[0].Code != "record_type_change_missing_required_fields" {
		t.Fatalf("unexpected missing-field preview: %+v", blockedPreview)
	}
	if !slices.ContainsFunc(blockedPreview.Fields, func(f workitemmodel.RecordTypeChangeFieldMappingPreview) bool {
		return f.SourceFieldID == "bug_only" && f.TargetFieldID == nil
	}) {
		t.Fatalf("expected bug_only dropped in preview fields: %+v", blockedPreview.Fields)
	}
	if !slices.ContainsFunc(blockedPreview.DroppedLinks, func(d workitemmodel.RecordTypeChangeDroppedLink) bool {
		return d.RelationID == "bug_only_rel" && d.Count == 1
	}) || !slices.ContainsFunc(blockedPreview.DroppedLinks, func(d workitemmodel.RecordTypeChangeDroppedLink) bool {
		return d.RelationID == "bug_limited" && d.Count == 1
	}) {
		t.Fatalf("expected dropped links for bug_only_rel and 2nd bug_limited: %+v", blockedPreview.DroppedLinks)
	}

	// Preview with required value, explicit status, and caller override winning over mapped value.
	input := workitembiz.RecordTypeChangeInput{
		TargetTypeID:     "requirement",
		TargetStatusID:   "designing",
		FieldMappings:    mappings,
		ExpectedRevision: rev,
		Values: map[string]json.RawMessage{
			"req_required": json.RawMessage(`"所有测试通过"`),
			"req_mapped":   json.RawMessage(`"调用方覆盖值"`),
		},
	}
	preview, err := world.WorkItems.PreviewRecordTypeChange(ctx, ownerActor, project.ID, bug.ID, input)
	must(t, err)
	if preview.Action != "change" || preview.PreviewHash == "" || preview.TargetStatusID != "designing" || len(preview.MissingFieldIDs) != 0 {
		t.Fatalf("expected viable preview, got %+v", preview)
	}

	changed, err := world.WorkItems.ChangeRecordType(ctx, ownerActor, project.ID, bug.ID, input, preview.PreviewHash)
	must(t, err)
	if changed.ID != bug.ID || changed.TypeID != "requirement" || changed.DisplayCode != "BUG-1" ||
		changed.Title != bug.Title || changed.Status != "designing" || changed.WorkflowID != "req-flow" {
		t.Fatalf("changed record header mismatch: %+v", changed)
	}
	// Check kept, label-matched option, partial multi_select, caller override, and dropped field.
	if string(changed.Values["note"]) != `"保留说明"` ||
		string(changed.Values["req_priority"]) != `"high"` ||
		string(changed.Values["req_labels"]) != `["a", "be"]` ||
		string(changed.Values["req_mapped"]) != `"调用方覆盖值"` ||
		string(changed.Values["req_required"]) != `"所有测试通过"` ||
		changed.Values["bug_only"] != nil {
		t.Fatalf("changed record values mismatch: %+v", changed.Values)
	}
	if !slices.Equal(changed.RoleAssignments["lead"], []string{owner.MemberID}) || len(changed.RoleAssignments["qa"]) != 0 {
		t.Fatalf("changed record roles mismatch: %+v", changed.RoleAssignments)
	}

	// Comments and followers stay.
	comments, err := world.WorkItems.RecordComments(ctx, ownerActor, project.ID, bug.ID, workitembiz.RecordPageQuery{Limit: 10})
	must(t, err)
	if len(comments.Items) != 1 || comments.Items[0].ID != comment.ID {
		t.Fatalf("comments did not survive type change: %+v", comments.Items)
	}
	followers, err := world.WorkItems.RecordFollowers(ctx, ownerActor, project.ID, bug.ID, workitembiz.RecordPageQuery{Limit: 10})
	must(t, err)
	if len(followers.Items) != 1 || followers.Items[0].MemberID != editor.MemberID {
		t.Fatalf("followers did not survive type change: %+v", followers.Items)
	}

	// Moved links exist in both directions; dropped links are gone.
	outLinks, err := world.WorkItems.ListRecordLinks(ctx, ownerActor, project.ID, bug.ID, workitembiz.RecordLinkQueryInput{RelationID: "req_epic", Direction: "outbound"})
	must(t, err)
	inLinks, err := world.WorkItems.ListRecordLinks(ctx, ownerActor, project.ID, bug.ID, workitembiz.RecordLinkQueryInput{RelationID: "epic_req", Direction: "inbound"})
	must(t, err)
	limLinks, err := world.WorkItems.ListRecordLinks(ctx, ownerActor, project.ID, bug.ID, workitembiz.RecordLinkQueryInput{RelationID: "req_limited", Direction: "outbound"})
	must(t, err)
	if len(outLinks.Items) != 1 || len(inLinks.Items) != 1 || len(limLinks.Items) != 1 {
		t.Fatalf("moved links mismatch: out=%d in=%d limited=%d", len(outLinks.Items), len(inLinks.Items), len(limLinks.Items))
	}

	// Event payload & record_workflow_migrations omission & history projection & status spans.
	var migrationRows int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_workflow_migrations WHERE (tenant_id, project_id, record_id) = ($1, $2, $3)`,
		owner.TenantID, project.ID, bug.ID).Scan(&migrationRows))
	if migrationRows != 0 {
		t.Fatalf("record_workflow_migrations should not be written for type change, got %d", migrationRows)
	}
	var detailsRaw []byte
	must(t, db.QueryRowContext(ctx, `SELECT details FROM audit_events WHERE (tenant_id, project_id, resource_id, event_type) = ($1, $2, $3, $4)`,
		owner.TenantID, project.ID, bug.ID, eventmodel.RecordTypeChangedEvent).Scan(&detailsRaw))
	var details struct {
		PreviousTypeID     string   `json:"previousTypeId"`
		TypeID             string   `json:"typeId"`
		PreviousStatus     string   `json:"previousStatus"`
		Status             string   `json:"status"`
		StatusCategory     string   `json:"statusCategory"`
		PreviousWorkflowID string   `json:"previousWorkflowId"`
		WorkflowID         string   `json:"workflowId"`
		FieldIDs           []string `json:"fieldIds"`
		DroppedFieldIDs    []string `json:"droppedFieldIds"`
	}
	must(t, json.Unmarshal(detailsRaw, &details))
	if details.PreviousTypeID != "bug" || details.TypeID != "requirement" ||
		details.PreviousStatus != "open" || details.Status != "designing" || details.StatusCategory != "in_progress" ||
		details.PreviousWorkflowID != "bug-flow" || details.WorkflowID != "req-flow" ||
		!slices.Contains(details.FieldIDs, "req_required") || !slices.Contains(details.DroppedFieldIDs, "bug_only") ||
		!slices.Contains(details.DroppedFieldIDs, "bug_labels") {
		t.Fatalf("unexpected type_changed event payload: %+v", details)
	}
	history, err := world.WorkItems.RecordHistory(ctx, ownerActor, project.ID, bug.ID, workitembiz.RecordPageQuery{Limit: 20})
	must(t, err)
	if !slices.ContainsFunc(history.Items, func(e workitembiz.RecordHistoryEntry) bool { return e.Type == eventmodel.RecordTypeChangedEvent }) {
		t.Fatalf("record history missing work_item.type_changed: %+v", history.Items)
	}
	for {
		worked, err := world.Views.RunNextStatusSpans(ctx)
		must(t, err)
		if !worked {
			break
		}
	}
	var spanCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM metric_work_item_status_spans WHERE (tenant_id, project_id, record_id) = ($1, $2, $3)`,
		owner.TenantID, project.ID, bug.ID).Scan(&spanCount))
	if spanCount < 2 {
		t.Fatalf("expected continuous status spans across type change, got %d", spanCount)
	}

	// Change to a type with a node flow (requirement -> delivery) and back (delivery -> requirement).
	toNodeInput := workitembiz.RecordTypeChangeInput{
		TargetTypeID:     "delivery",
		ExpectedRevision: currentWorkItemRevision(t, world, owner, project.ID, bug.ID),
	}
	toNodePreview, err := world.WorkItems.PreviewRecordTypeChange(ctx, ownerActor, project.ID, bug.ID, toNodeInput)
	must(t, err)
	if toNodePreview.Action != "change" || toNodePreview.TargetWorkflowID != "delivery-flow" || toNodePreview.TargetStatusID != "queued" {
		t.Fatalf("preview to node flow unexpected: %+v", toNodePreview)
	}
	asNode, err := world.WorkItems.ChangeRecordType(ctx, ownerActor, project.ID, bug.ID, toNodeInput, toNodePreview.PreviewHash)
	must(t, err)
	if asNode.TypeID != "delivery" || asNode.Status != "queued" || !asNode.HasNodeFlow {
		t.Fatalf("record did not enter node flow: %+v", asNode)
	}
	nodeFlow, err := world.Nodes.RecordNodeFlow(ctx, ownerActor, project.ID, bug.ID)
	must(t, err)
	if workflowBatchAttempt(t, nodeFlow, "intake", 1).State != "active" {
		t.Fatalf("expected active intake attempt 1: %+v", nodeFlow)
	}
	_, err = world.Nodes.ActOnRecordNode(ctx, ownerActor, project.ID, bug.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: batchNodeActionFixtureRevision(t, world, owner, project.ID, bug.ID, "intake"), Attempt: 1, Action: "confirm",
	})
	must(t, err)

	backInput := workitembiz.RecordTypeChangeInput{
		TargetTypeID:     "requirement",
		ExpectedRevision: currentWorkItemRevision(t, world, owner, project.ID, bug.ID),
		Values:           map[string]json.RawMessage{"req_required": json.RawMessage(`"回归完成"`)},
	}
	backPreview, err := world.WorkItems.PreviewRecordTypeChange(ctx, ownerActor, project.ID, bug.ID, backInput)
	must(t, err)
	if backPreview.Action != "change" || backPreview.TargetStatusID != "open" {
		t.Fatalf("preview back from node flow unexpected: %+v", backPreview)
	}
	backRecord, err := world.WorkItems.ChangeRecordType(ctx, ownerActor, project.ID, bug.ID, backInput, backPreview.PreviewHash)
	must(t, err)
	if backRecord.TypeID != "requirement" || backRecord.HasNodeFlow || backRecord.Status != "open" {
		t.Fatalf("record did not leave node flow cleanly: %+v", backRecord)
	}
}

func TestRecordTypeChangeBlockedStatesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space1, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "阻塞状态空间一")
	must(t, err)
	space2, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "阻塞状态空间二")
	must(t, err)
	def := typeChangeTestDefinition()
	rel1 := publishAPITestTemplate(t, world, owner, space1.ID, def)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{Name: "阻塞主项目", SpaceID: space1.ID}, rel1)
	must(t, err)
	rel2 := publishAPITestTemplate(t, world, owner, space2.ID, def)
	otherProject, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{Name: "阻塞跨空间项目", SpaceID: space2.ID}, rel2)
	must(t, err)
	cfg, err := world.Definition.Config(ctx, definitionActorForAPITest(t, owner), project.ID)
	must(t, err)

	ownerActor := workItemActorForAPITest(t, owner)
	dummyHash := strings.Repeat("a", 64)
	assertBlocked := func(name, recID, targetType string, rev workitemmodel.WorkItemRevision, wantCode string) {
		t.Helper()
		in := workitembiz.RecordTypeChangeInput{
			TargetTypeID: targetType, ExpectedRevision: rev,
			Values: map[string]json.RawMessage{"req_required": json.RawMessage(`"ok"`)},
		}
		if targetType != "requirement" {
			in.Values = nil
		}
		preview, err := world.WorkItems.PreviewRecordTypeChange(ctx, ownerActor, project.ID, recID, in)
		must(t, err)
		if preview.Action != "blocked" || !slices.ContainsFunc(preview.Issues, func(issue configmodel.ConfigurationIssue) bool { return issue.Code == wantCode }) {
			t.Fatalf("%s preview = %+v, want issue %q", name, preview, wantCode)
		}
		_, err = world.WorkItems.ChangeRecordType(ctx, ownerActor, project.ID, recID, in, dummyHash)
		requireDomainError(t, err, http.StatusConflict, wantCode)
	}

	makeBug := func(title string) workitemmodel.Record {
		rec, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: title}, "")
		must(t, err)
		return rec
	}

	// Same type, missing target type, disabled target type.
	plain := makeBug("普通缺陷")
	plainRev := currentWorkItemRevision(t, world, owner, project.ID, plain.ID)
	assertBlocked("same type", plain.ID, "bug", plainRev, "record_type_change_same_type")
	assertBlocked("missing target type", plain.ID, "nonexistent", plainRev, "record_type_change_target_type_missing")
	assertBlocked("disabled target type", plain.ID, "retired", plainRev, "record_type_change_target_type_disabled")

	// Archived record.
	archived := makeBug("已归档缺陷")
	_, err = world.WorkItems.SetRecordArchived(ctx, ownerActor, project.ID, archived.ID, currentWorkItemRevision(t, world, owner, project.ID, archived.ID), true)
	must(t, err)
	archivedForm, err := world.WorkItems.RecordDetailForm(ctx, ownerActor, project.ID, archived.ID)
	must(t, err)
	assertBlocked("archived", archived.ID, "requirement", archivedForm.RecordRevision, "record_type_change_archived")

	// Soft-deleted record in recycle bin.
	deleted := makeBug("回收站缺陷")
	delRev := currentWorkItemRevision(t, world, owner, project.ID, deleted.ID)
	must(t, world.WorkItems.DeleteRecord(ctx, ownerActor, project.ID, deleted.ID, delRev))
	assertBlocked("deleted", deleted.ID, "requirement", delRev, "record_type_change_deleted")

	// Bound node task (owner of bound task).
	nodeOwner, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "带绑定任务的交付项", RoleAssignments: map[string][]string{"lead": {owner.MemberID}},
	}, "")
	must(t, err)
	subtask, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "task", Title: "绑定子任务", OwnerID: nodeOwner.ID,
	}, "")
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO record_node_task_bindings
		(tenant_id, project_id, task_id, owner_id, owner_type_id, owner_flow_revision, owner_flow_key, owner_workflow_epoch, owner_node_id)
		VALUES ($1, $2, $3, $4, 'delivery', $5, 'delivery-flow', 0, 'intake')`,
		owner.TenantID, project.ID, subtask.ID, nodeOwner.ID, cfg.Revision)
	must(t, err)
	assertBlocked("bound task owner", nodeOwner.ID, "requirement", currentWorkItemRevision(t, world, owner, project.ID, nodeOwner.ID), "record_type_change_bound_task")

	// Published plan and draft plan.
	withPublishedPlan := makeBug("带已发布计划")
	_, err = db.ExecContext(ctx, `INSERT INTO record_plan_revisions
		(tenant_id, project_id, record_id, revision, record_revision, flow_config_revision, flow_key, node_schedules, milestones)
		VALUES ($1, $2, $3, 1, $4, $5, 'bug-flow', '[]'::jsonb, '[]'::jsonb)`,
		owner.TenantID, project.ID, withPublishedPlan.ID, withPublishedPlan.Revision, cfg.Revision)
	must(t, err)
	assertBlocked("published plan", withPublishedPlan.ID, "requirement", currentWorkItemRevision(t, world, owner, project.ID, withPublishedPlan.ID), "record_type_change_has_plan")

	withDraftPlan := makeBug("带计划草稿")
	_, err = db.ExecContext(ctx, `INSERT INTO record_plan_drafts (tenant_id, project_id, record_id, revision)
		VALUES ($1, $2, $3, 1)`, owner.TenantID, project.ID, withDraftPlan.ID)
	must(t, err)
	assertBlocked("draft plan", withDraftPlan.ID, "requirement", currentWorkItemRevision(t, world, owner, project.ID, withDraftPlan.ID), "record_type_change_has_plan")

	// Generated deliverable (both source and deliverable blocked).
	delivSource := makeBug("交付物来源")
	delivChild := makeBug("生成交付物")
	_, err = db.ExecContext(ctx, `INSERT INTO record_plan_generated_deliverables
		(tenant_id, project_id, source_id, source_node_id, source_workflow_id, source_workflow_epoch, binding_id, source_config_revision, deliverable_id)
		VALUES ($1, $2, $3, '', '', 0, 'bind-1', $4, $5)`,
		owner.TenantID, project.ID, delivSource.ID, cfg.Revision, delivChild.ID)
	must(t, err)
	assertBlocked("deliverable source", delivSource.ID, "requirement", currentWorkItemRevision(t, world, owner, project.ID, delivSource.ID), "record_type_change_review_deliverable")
	assertBlocked("deliverable child", delivChild.ID, "requirement", currentWorkItemRevision(t, world, owner, project.ID, delivChild.ID), "record_type_change_review_deliverable")

	// Open review issue gate.
	reviewSource, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "评审门禁来源", RoleAssignments: map[string][]string{"lead": {owner.MemberID}},
	}, "")
	must(t, err)
	reviewIssue := makeBug("未关闭评审问题")
	_, err = db.ExecContext(ctx, `INSERT INTO record_review_issues
		(tenant_id, project_id, issue_record_id, source_record_id, source_node_id, source_node_attempt,
		 source_flow_config_revision, source_workflow_id, source_workflow_epoch, gate_node_id, gate_workflow_epoch, gate_from_attempt, relation_id)
		VALUES ($1, $2, $3, $4, 'intake', 1, $5, 'delivery-flow', 0, 'intake', 0, 1, 'review_issue')`,
		owner.TenantID, project.ID, reviewIssue.ID, reviewSource.ID, cfg.Revision)
	must(t, err)
	assertBlocked("open review gate source", reviewSource.ID, "requirement", currentWorkItemRevision(t, world, owner, project.ID, reviewSource.ID), "record_type_change_open_review_issues")

	// Cross-space link.
	csLocal := makeBug("跨空间本地项")
	csRemote, err := createAPITestRecord(t, world.WorkItems, ctx, owner, otherProject.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "跨空间对端项"}, "")
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO cross_space_relations
		(tenant_id, id, name, reverse_name, source_space_id, source_project_id, source_type_id, target_space_id, target_project_id, target_type_id, state, revision)
		VALUES ($1, 'cs-rel', '跨空间', '反向跨空间', $2, $3, 'bug', $4, $5, 'bug', 'active', 1)`,
		owner.TenantID, space1.ID, project.ID, space2.ID, otherProject.ID)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO cross_space_record_links
		(tenant_id, id, relation_id, source_space_id, source_project_id, source_type_id, source_record_id, target_space_id, target_project_id, target_type_id, target_record_id)
		VALUES ($1, 'cs-link-1', 'cs-rel', $2, $3, 'bug', $4, $5, $6, 'bug', $7)`,
		owner.TenantID, space1.ID, project.ID, csLocal.ID, space2.ID, otherProject.ID, csRemote.ID)
	must(t, err)
	assertBlocked("cross-space link", csLocal.ID, "requirement", currentWorkItemRevision(t, world, owner, project.ID, csLocal.ID), "record_type_change_has_cross_space_links")

	// Anchors metric snapshot.
	metricAnchor := makeBug("指标快照锚点")
	detailChartID, err := platformid.NewString()
	must(t, err)
	streamID, err := platformid.NewString()
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO project_type_detail_chart_ids (tenant_id, id, project_id, type_id, chart_key)
		VALUES ($1, $2, $3, 'bug', 'chart-1')`, owner.TenantID, detailChartID, project.ID)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO metric_chart_snapshot_streams
		(tenant_id, id, owner_kind, detail_chart_id, anchor_project_id, anchor_type_id, anchor_record_id, write_revision)
		VALUES ($1, $2, 'work_item_type_detail', $3, $4, 'bug', $5, 1)`,
		owner.TenantID, streamID, detailChartID, project.ID, metricAnchor.ID)
	must(t, err)
	assertBlocked("metric snapshot anchor", metricAnchor.ID, "requirement", currentWorkItemRevision(t, world, owner, project.ID, metricAnchor.ID), "record_type_change_anchors_metric_snapshots")

	// Plan activity dependency on its nodes.
	depRoot, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "被计划活动依赖的节点项", RoleAssignments: map[string][]string{"lead": {owner.MemberID}},
	}, "")
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO record_plan_activity_dependencies
		(tenant_id, project_id, root_record_id, target_record_id, target_node_id, predecessor_record_id, predecessor_node_id, kind)
		VALUES ($1, $2, $3, $3, 'review', $3, 'intake', 'finish_to_start')`,
		owner.TenantID, project.ID, depRoot.ID)
	must(t, err)
	assertBlocked("plan activity dependency", depRoot.ID, "requirement", currentWorkItemRevision(t, world, owner, project.ID, depRoot.ID), "record_type_change_plan_dependencies")
}

func TestRecordTypeChangePermissionsAndConcurrencyOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	restrictedEditor := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	viewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}

	must(t, world.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	adminOnlyGroup, err := world.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, owner), owner.RequestID, identitymodel.CreateTenantPermissionGroupInput{
		Name: "Admin only hidden field readers", MemberIDs: []string{owner.MemberID},
	})
	must(t, err)
	reqCreatorsGroup, err := world.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, owner), owner.RequestID, identitymodel.CreateTenantPermissionGroupInput{
		Name: "Requirement creators", MemberIDs: []string{owner.MemberID, editor.MemberID},
	})
	must(t, err)

	def := typeChangeTestDefinition()
	def.Fields = append(def.Fields, configmodel.ProjectField{ID: "secret_note", Key: "secret_note", Name: "机密说明", Kind: "text"})
	def.Types[0].FieldBindings = append(def.Types[0].FieldBindings, configmodel.ProjectFieldBinding{
		FieldID: "secret_note", ReadGroupIDs: []string{adminOnlyGroup.ID}, WriteGroupIDs: []string{adminOnlyGroup.ID},
	})
	def.Types[1].ActionPolicy = &configmodel.WorkItemActionPolicy{
		Create: &configmodel.WorkItemActionRule{GroupIDs: []string{reqCreatorsGroup.ID}},
	}

	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "权限与并发空间")
	must(t, err)
	release := publishAPITestTemplate(t, world, owner, space.ID, def)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{Name: "权限与并发项目", SpaceID: space.ID}, release)
	must(t, err)
	for _, member := range []struct {
		actor testworld.Actor
		role  string
	}{{editor, "editor"}, {restrictedEditor, "editor"}, {viewer, "viewer"}} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, member.actor.MemberID, member.role)
		must(t, err)
	}

	ownerActor := workItemActorForAPITest(t, owner)
	editorActor := workItemActorForAPITest(t, editor)
	noCreateActor := workItemActorForAPITest(t, restrictedEditor)
	viewerActor := workItemActorForAPITest(t, viewer)

	// Record with hidden field populated, and one with it empty, must answer the
	// same to an editor so empty vs populated hidden values cannot be probed.
	secretBug, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "含隐藏字段的缺陷",
		Values: map[string]json.RawMessage{"secret_note": json.RawMessage(`"仅管理员可见"`)},
	}, "")
	must(t, err)
	emptySecretBug, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "未填写隐藏字段的缺陷",
	}, "")
	must(t, err)
	editorInput := workitembiz.RecordTypeChangeInput{
		TargetTypeID:     "requirement",
		ExpectedRevision: currentWorkItemRevision(t, world, editor, project.ID, secretBug.ID),
		Values:           map[string]json.RawMessage{"req_required": json.RawMessage(`"ok"`)},
	}
	_, err = world.WorkItems.PreviewRecordTypeChange(ctx, editorActor, project.ID, secretBug.ID, editorInput)
	requireDomainError(t, err, http.StatusConflict, "type_change_requires_administrator")
	_, err = world.WorkItems.ChangeRecordType(ctx, editorActor, project.ID, secretBug.ID, editorInput, strings.Repeat("b", 64))
	requireDomainError(t, err, http.StatusConflict, "type_change_requires_administrator")

	emptyEditorInput := workitembiz.RecordTypeChangeInput{
		TargetTypeID:     "requirement",
		ExpectedRevision: currentWorkItemRevision(t, world, editor, project.ID, emptySecretBug.ID),
		Values:           map[string]json.RawMessage{"req_required": json.RawMessage(`"ok"`)},
	}
	_, err = world.WorkItems.PreviewRecordTypeChange(ctx, editorActor, project.ID, emptySecretBug.ID, emptyEditorInput)
	requireDomainError(t, err, http.StatusConflict, "type_change_requires_administrator")
	_, err = world.WorkItems.ChangeRecordType(ctx, editorActor, project.ID, emptySecretBug.ID, emptyEditorInput, strings.Repeat("b", 64))
	requireDomainError(t, err, http.StatusConflict, "type_change_requires_administrator")

	// Agent member token -> 403 agent_token_read_only on both preview and apply.
	agentMember, err := world.Identity.CreateTenantMember(ctx, identityTestSubject(t, owner), "type-change-agent", identitybiz.CreateTenantMemberInput{
		Name: "类型变更智能体", Kind: "agent",
	})
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, agentMember.ID, "editor")
	must(t, err)
	agentActor := workItemActorForAPITest(t, testworld.Actor{TenantID: owner.TenantID, MemberID: agentMember.ID})
	_, err = world.WorkItems.PreviewRecordTypeChange(ctx, agentActor, project.ID, secretBug.ID, editorInput)
	requireDomainError(t, err, http.StatusForbidden, "agent_token_read_only")
	_, err = world.WorkItems.ChangeRecordType(ctx, agentActor, project.ID, secretBug.ID, editorInput, strings.Repeat("d", 64))
	requireDomainError(t, err, http.StatusForbidden, "agent_token_read_only")

	// Viewer -> 403 project_read_only.
	viewerInput := workitembiz.RecordTypeChangeInput{
		TargetTypeID:     "requirement",
		ExpectedRevision: currentWorkItemRevision(t, world, viewer, project.ID, secretBug.ID),
		Values:           map[string]json.RawMessage{"req_required": json.RawMessage(`"ok"`)},
	}
	_, err = world.WorkItems.PreviewRecordTypeChange(ctx, viewerActor, project.ID, secretBug.ID, viewerInput)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")

	// Member without create right on target type -> 403 record_action_forbidden.
	noCreateInput := workitembiz.RecordTypeChangeInput{
		TargetTypeID:     "requirement",
		ExpectedRevision: currentWorkItemRevision(t, world, restrictedEditor, project.ID, secretBug.ID),
		Values:           map[string]json.RawMessage{"req_required": json.RawMessage(`"ok"`)},
	}
	_, err = world.WorkItems.PreviewRecordTypeChange(ctx, noCreateActor, project.ID, secretBug.ID, noCreateInput)
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")

	// Application actor -> 403 application_operation_forbidden.
	appSub, err := authz.NewInstallationSubject(owner.TenantID, "app-1", "inst-1")
	must(t, err)
	appActor := workitemmodel.Actor{Subject: appSub, RequestID: "app-req"}
	_, err = world.WorkItems.PreviewRecordTypeChange(ctx, appActor, project.ID, secretBug.ID, editorInput)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = world.WorkItems.ChangeRecordType(ctx, appActor, project.ID, secretBug.ID, editorInput, strings.Repeat("c", 64))
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	// Admin succeeds even with hidden field, and stale preview / stale revision are rejected with 409.
	adminInput := workitembiz.RecordTypeChangeInput{
		TargetTypeID:     "requirement",
		ExpectedRevision: currentWorkItemRevision(t, world, owner, project.ID, secretBug.ID),
		Values:           map[string]json.RawMessage{"req_required": json.RawMessage(`"管理员完成"`)},
	}
	preview, err := world.WorkItems.PreviewRecordTypeChange(ctx, ownerActor, project.ID, secretBug.ID, adminInput)
	must(t, err)
	if preview.Action != "change" || preview.PreviewHash == "" {
		t.Fatalf("admin preview should succeed: %+v", preview)
	}
	// Stale preview hash (mismatched hash with current revision).
	_, err = world.WorkItems.ChangeRecordType(ctx, ownerActor, project.ID, secretBug.ID, adminInput, strings.Repeat("0", 64))
	requireDomainError(t, err, http.StatusConflict, "stale_workflow_migration_preview")

	// Stale revision after concurrent edit.
	newTitle := "并发修改后的标题"
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, secretBug.ID, workitemtx.UpdateRecordTxInput{
		Revision: secretBug.Revision, Title: &newTitle,
	})
	must(t, err)
	_, err = world.WorkItems.ChangeRecordType(ctx, ownerActor, project.ID, secretBug.ID, adminInput, preview.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")

	// Two parallel type changes on the same work item: exactly one succeeds and
	// the other fails with stale_revision, and history never leaks secret_note.
	freshAdminInput := workitembiz.RecordTypeChangeInput{
		TargetTypeID:     "requirement",
		ExpectedRevision: currentWorkItemRevision(t, world, owner, project.ID, secretBug.ID),
		Values:           map[string]json.RawMessage{"req_required": json.RawMessage(`"并发完成"`)},
	}
	freshPreview, err := world.WorkItems.PreviewRecordTypeChange(ctx, ownerActor, project.ID, secretBug.ID, freshAdminInput)
	must(t, err)
	if freshPreview.Action != "change" || freshPreview.PreviewHash == "" {
		t.Fatalf("fresh admin preview failed: %+v", freshPreview)
	}
	errsCh := make(chan error, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			_, callErr := world.WorkItems.ChangeRecordType(ctx, ownerActor, project.ID, secretBug.ID, freshAdminInput, freshPreview.PreviewHash)
			errsCh <- callErr
		})
	}
	wg.Wait()
	close(errsCh)
	var succeeded int
	var conflicts []error
	for callErr := range errsCh {
		if callErr == nil {
			succeeded++
		} else {
			conflicts = append(conflicts, callErr)
		}
	}
	if succeeded != 1 || len(conflicts) != 1 {
		t.Fatalf("parallel type changes: succeeded=%d conflicts=%v", succeeded, conflicts)
	}
	requireDomainError(t, conflicts[0], http.StatusConflict, "stale_revision")

	editorHistory, err := world.WorkItems.RecordHistory(ctx, editorActor, project.ID, secretBug.ID, workitembiz.RecordPageQuery{Limit: 20})
	must(t, err)
	for _, entry := range editorHistory.Items {
		if strings.Contains(string(entry.Data), "secret_note") {
			t.Fatalf("editor history leaked secret_note in data: %s", entry.Data)
		}
		for _, ch := range entry.Changes {
			if ch.FieldID == "secret_note" {
				t.Fatalf("editor history leaked secret_note in changes: %+v", ch)
			}
		}
	}
}

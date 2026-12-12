package api_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"ones.local/backend/internal/app/command/nodecomplete"
	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/notificationcontract"
	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/planning"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/kernel/configmodel"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/projectfixture"
	"slices"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/tools/testworld/notificationfixture"
)

func TestMemberNotificationActionsUseLiveNodeAuthorizationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	notifications := repo.Notifications
	domainworkitem.WithNotificationIntentReader(workitemcontract.NotificationIntentReader{
		Seed: notifications.NotificationActionSeedTx, CheckCandidate: notifications.CheckNotificationActionCandidateTx,
	})(repo.WorkItems)
	crossSpace := repo.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	owner := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	other := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "通知节点操作")
	must(t, err)
	definition := projectfixture.BatchWorkflowMigrationDefinition()
	definition.Types[0].IsTask, definition.Types[1].IsTask = true, true
	definition.Types[0].FieldBindings[0].WriteRoleIDs = []string{"lead"}
	definition.Types[0].FieldBindings[0].ReadRoleIDs = []string{"lead"}
	definition.Types[0].PlanDeliverables = &configmodel.ProjectPlanDeliverables{Generate: []configmodel.ProjectPlanDeliverableGeneration{{
		ID: "required-task", TargetTypeID: "artifact", Title: "工作项验收材料", RequireCompletion: true,
	}}}
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{
		ID: "artifact", Key: "artifact", Name: "审批材料", Visibility: "participants",
		WorkflowIDs: []string{"issue-flow"}, DefaultWorkflowID: "issue-flow",
	})
	review := &definition.Workflows[0].NodeFlow.Nodes[1]
	review.Restricted = true
	review.AssigneeMode = workitemcontract.NodeAssigneeModeRoleScope
	review.ReturnToNodeIDs = []string{"intake"}
	review.FormID = "evidence-form"
	review.PlanDeliverables = &configmodel.ProjectPlanDeliverables{Generate: []configmodel.ProjectPlanDeliverableGeneration{{
		ID: "required", TargetTypeID: "artifact", Title: "内部审批材料", RequireCompletion: true,
	}}}
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, definition)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "通知节点操作", SpaceID: space.ID}, release)
	must(t, err)
	originSpace, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "通知前置空间")
	must(t, err)
	originRelease := publishViewFixtureTemplate(t, repo, admin, originSpace.ID, definition)
	originProject, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "通知前置项目", SpaceID: originSpace.ID}, originRelease)
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, notificationCrossSpaceActor(admin), originSpace.ID, crossspacecontract.CreateCrossSpaceRelationInput{
		Name: "通知节点前置", ReverseName: "通知前置项",
		Source: crossspacecontract.CrossSpaceRelationEndpoint{SpaceID: originSpace.ID, ProjectID: originProject.ID, TypeID: "issue", WorkflowIDs: []string{"issue-flow"}},
		Target: crossspacecontract.CrossSpaceRelationEndpoint{SpaceID: space.ID, ProjectID: project.ID, TypeID: "delivery", WorkflowIDs: []string{"delivery-flow"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, notificationCrossSpaceActor(admin), space.ID, relation.ID, relation.Revision)
	must(t, err)
	const direction = crossspacecontract.CrossSpaceSyncSourceToTarget
	grant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, notificationCrossSpaceActor(admin), originSpace.ID, relation.ID, direction,
		crossspacecontract.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{"issue-flow"}})
	must(t, err)
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, notificationCrossSpaceActor(admin), space.ID, relation.ID, direction, crossspacecontract.CrossSpaceFlowRulesInput{
		Enabled: true, ExpectedGrantRevision: grant.Grant.Revision, Rules: []crossspacecontract.CrossSpaceFlowRule{{
			Name: "审批前置", Mode: crossspacecontract.CrossSpaceFlowPrerequisite,
			Source: crossspacecontract.CrossSpaceFlowSource{Kind: crossspacecontract.CrossSpaceFlowStatusTransition, WorkflowID: "issue-flow", FromStatusID: "reviewing", ToStatusID: "closed"},
			Target: crossspacecontract.CrossSpaceFlowTarget{WorkflowID: "delivery-flow", NodeID: "review"},
		}},
	})
	must(t, err)
	for _, member := range []testworld.Actor{owner, other} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemcontract.CreateWorkItemInput{TypeID: "delivery", Title: "节点操作通知记录",
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "qa": {owner.MemberID}},
		Values:          map[string]json.RawMessage{"evidence": json.RawMessage(`"初始验证记录"`)},
	}, "")
	must(t, err)
	intake, err := repo.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID)
	must(t, err)
	flow, err := repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, "intake",
		workitemcontract.RecordNodeActionInput{Revision: requireNodeState(t, intake, "intake", "active").ActionRevision, Attempt: 1, Action: "confirm"})
	must(t, err)
	for _, member := range []testworld.Actor{owner, other} {
		must(t, repo.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, member), project.ID, item.ID, "", true))
	}
	_, err = repo.WorkItems.SetRecordNodeAssignees(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, "review",
		workitemcontract.SetRecordNodeAssigneesInput{Revision: requireNodeState(t, flow, "review", "active").AssigneeRevision, MemberIDs: []string{owner.MemberID}})
	must(t, err)
	ownerRevision := func() workitemcontract.RecordNodeRevision {
		t.Helper()
		flow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID)
		must(t, err)
		return requireNodeState(t, flow, "review", "active").ActionRevision
	}
	read := func(actor testworld.Actor, id string) notificationfixture.MemberNotification {
		t.Helper()
		page, err := notifications.MemberNotifications(ctx, notificationSubject(actor), notificationfixture.MemberNotificationQuery{})
		must(t, err)
		for _, note := range page.Items {
			if note.RecordID == item.ID && (id == "" || note.ID == id) {
				if note.Content == nil || note.Content.Link == nil {
					t.Fatalf("notification lost its readable record: %+v", note)
				}
				return note
			}
		}
		t.Fatalf("expected an inbox notification for %s: %+v", actor.MemberID, page)
		return notificationfixture.MemberNotification{}
	}
	blocked := read(owner, "")
	if !blocked.Actionable || blocked.Content.Link.NodeID != "review" || len(blocked.Content.Actions) != 2 ||
		blocked.Content.Actions[0].Action != "confirm" || blocked.Content.Actions[1].Action != "return" ||
		blocked.Content.Actions[1].TargetNodeID != "intake" {
		t.Fatalf("private prerequisites changed the available submissions: %+v", blocked.Content)
	}
	// The deferred route uses the same projected revision for direct admission
	// and the real inbox candidate, independent of native readiness gates.
	var submissionNode configmodel.RecordNode
	submissionActions := func(note notificationfixture.MemberNotification) configmodel.RecordNode {
		t.Helper()
		flow, err := repo.WorkItems.RecordNodeSubmissionFlow(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID)
		notification := note
		must(t, err)
		node := requireNodeState(t, flow, "review", "active")
		if !node.CanSubmit || node.CanSubmitOverride || !node.SubmissionRevision.Valid() ||
			node.CanConfirm || node.ConfirmationCompletes || node.CanOverrideConfirmation || node.BlockingReason != "" ||
			node.OverallConclusionRequired || len(node.CompletingConclusionIDs) != 0 || len(node.SubmitFieldIDs) != 0 {
			t.Fatalf("unexpected deferred admission or readiness disclosed: %+v", node)
		}
		if !notification.Actionable || len(notification.Content.Actions) != 2 {
			t.Fatalf("deferred notification did not offer confirm and return: %+v", notification.Content)
		}
		var seed []byte
		must(t, db.QueryRowContext(ctx, `SELECT action_seed FROM member_notifications WHERE (tenant_id,id)=($1,$2)`, owner.TenantID, note.ID).Scan(&seed))
		for i, action := range notification.Content.Actions {
			if action.Revision != node.SubmissionRevision || action.NodeID != "review" || action.Attempt != node.Attempt ||
				action.Action != []string{"confirm", "return"}[i] || (action.Action == "return" && action.TargetNodeID != "intake") {
				t.Fatalf("notification and direct admission scope diverged: %+v", action)
			}
			checkNotificationActionToken(t, action, seed, owner, project.ID, item.ID, note.ID)
		}
		return node
	}
	admit := func(actor testworld.Actor, node configmodel.RecordNode, values map[string]json.RawMessage, batch bool) error {
		t.Helper()
		return repo.Nodes.AdmitRecordNodeSubmission(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID, node.NodeID,
			workitemcontract.RecordNodeActionInput{Revision: node.SubmissionRevision, Attempt: node.Attempt, Action: "confirm", Values: values}, batch)
	}
	submissionNode = submissionActions(blocked)
	must(t, admit(owner, submissionNode, nil, false))
	must(t, admit(owner, submissionNode, nil, true))
	returnSubmission := workitemcontract.RecordNodeActionInput{Revision: submissionNode.SubmissionRevision,
		Attempt: submissionNode.Attempt, Action: "return", TargetNodeID: "intake", Reason: "返工"}
	must(t, repo.Nodes.AdmitRecordNodeSubmission(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, submissionNode.NodeID, returnSubmission, false))
	returnSubmission.TargetNodeID = "review"
	requireDomainError(t, repo.Nodes.AdmitRecordNodeSubmission(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, submissionNode.NodeID,
		returnSubmission, false), http.StatusConflict, "invalid_node_return")
	overrideSubmission := workitemcontract.RecordNodeActionInput{Revision: submissionNode.SubmissionRevision,
		Attempt: submissionNode.Attempt, Action: "override_confirm", Reason: "代办"}
	requireDomainError(t, repo.Nodes.AdmitRecordNodeSubmission(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, submissionNode.NodeID,
		overrideSubmission, false), http.StatusForbidden, "business_line_node_override_forbidden")
	requireDomainError(t, admit(other, submissionNode, nil, false), http.StatusForbidden, "node_assignee_required")
	requireDomainError(t, admit(owner, submissionNode, map[string]json.RawMessage{"evidence": json.RawMessage(`"guessed"`)}, false),
		http.StatusForbidden, "field_write_forbidden")
	requireDomainError(t, admit(owner, submissionNode, map[string]json.RawMessage{"unknown": json.RawMessage(`"guessed"`)}, false),
		http.StatusForbidden, "field_write_forbidden")
	confirm := workitemcontract.RecordNodeActionInput{Revision: ownerRevision(), Attempt: 1, Action: "confirm"}
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, "review", confirm)
	requireDomainError(t, err, http.StatusConflict, "cross_space_flow_prerequisite_unmet")
	if denied := read(other, ""); denied.Actionable || denied.Content.Link.NodeID != "" || len(denied.Content.Actions) != 0 {
		t.Fatalf("unassigned member received restricted round actions: %+v", denied.Content)
	}
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, other), project.ID, item.ID, "review", confirm)
	requireDomainError(t, err, http.StatusForbidden, "node_assignee_required")

	origin, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, originProject.ID, workitemcontract.CreateWorkItemInput{TypeID: "issue", Title: "前置任务"}, "")
	must(t, err)
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, notificationCrossSpaceActor(admin), originProject.ID, origin.ID, crossspacecontract.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: project.ID, TargetRecordID: item.ID,
	})
	must(t, err)
	closeArtifact := func(projectID string, artifact workitemcontract.Record) {
		t.Helper()
		for _, status := range []string{"reviewing", "closed"} {
			artifact, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, projectID, artifact.ID,
				workitemcontract.UpdateRecordTxInput{Revision: artifact.Revision, Status: &status})
			must(t, err)
		}
	}
	closeArtifact(originProject.ID, origin)
	confirm.Revision = ownerRevision()
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, "review", confirm)
	requireDomainError(t, err, http.StatusConflict, "plan_deliverable_incomplete")
	submissionActions(read(owner, blocked.ID))

	plan, err := repo.Planning.RecordPlan(ctx, planningActorForAPITest(t, admin), project.ID, item.ID)
	must(t, err)
	artifactFor := func(bindingID string) workitemcontract.Record {
		t.Helper()
		for _, row := range plan.Rows {
			for _, generated := range row.GeneratedDeliverables {
				if generated.BindingID == bindingID {
					artifact, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, generated.RecordID)
					must(t, err)
					return artifact
				}
			}
		}
		t.Fatalf("missing generated deliverable %q", bindingID)
		return workitemcontract.Record{}
	}
	closeArtifact(project.ID, artifactFor("required"))
	current, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID)
	must(t, err)
	current, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, item.ID, workitemcontract.UpdateRecordTxInput{
		Revision: current.Revision, Values: map[string]json.RawMessage{"evidence": json.RawMessage("null")},
	})
	must(t, err)
	confirm.Revision = ownerRevision()
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, "review", confirm)
	requireDomainError(t, err, http.StatusBadRequest, "transition_required_field")
	withField := confirm
	withField.Values = map[string]json.RawMessage{"evidence": json.RawMessage(`"由节点负责人补充"`)}
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, "review", withField)
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	submissionActions(read(owner, blocked.ID))
	if missing := submissionActions(read(owner, blocked.ID)); missing.SubmissionRevision != submissionNode.SubmissionRevision {
		t.Fatalf("private required-field presence changed submit revision: %s / %s", submissionNode.SubmissionRevision, missing.SubmissionRevision)
	}
	must(t, admit(owner, submissionNode, nil, false))
	title := "节点操作通知记录改名"
	item, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, item.ID,
		workitemcontract.UpdateRecordTxInput{Revision: current.Revision, Title: &title, Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"管理员已补充"`)}})
	must(t, err)
	confirm.Revision = ownerRevision()
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, "review", confirm)
	requireDomainError(t, err, http.StatusConflict, "plan_deliverable_incomplete")
	submissionActions(read(owner, blocked.ID))
	closeArtifact(project.ID, artifactFor("required-task"))
	upstream, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, originProject.ID, workitemcontract.CreateWorkItemInput{TypeID: "issue", Title: "工作项结束前置"}, "")
	must(t, err)
	current, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID)
	must(t, err)
	_, err = repo.Planning.UpdateCrossProjectPlanDependency(ctx, planningActorForAPITest(t, admin), project.ID, item.ID, planning.UpdateCrossProjectPlanDependencyInput{
		TargetID: "record:" + item.ID, Revision: notificationPlanActivityRevision(t, repo, admin, project.ID, item.ID, "record:"+item.ID), Kind: "finish_to_finish",
		Predecessor: planningcontract.CrossProjectPlanEndpoint{ProjectID: originProject.ID, RootRecordID: upstream.ID, ActivityID: "record:" + upstream.ID},
	})
	must(t, err)
	confirm.Revision = ownerRevision()
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, "review", confirm)
	requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_finish")
	submissionActions(read(owner, blocked.ID))
	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), originProject.ID, upstream.ID)
	requireViewStatus(t, err, http.StatusNotFound)
	beforeFinish := submissionActions(read(owner, blocked.ID))
	must(t, admit(owner, beforeFinish, nil, false))
	closeArtifact(originProject.ID, upstream)
	afterFinish := submissionActions(read(owner, blocked.ID))
	if afterFinish.SubmissionRevision != beforeFinish.SubmissionRevision {
		t.Fatalf("an unreadable source rotated the receipt precondition: %s / %s", beforeFinish.SubmissionRevision, afterFinish.SubmissionRevision)
	}
	must(t, admit(owner, beforeFinish, nil, false))
	mintedAt := time.Now().UTC()
	active := read(owner, blocked.ID)
	if len(active.Content.Actions) != 2 || !active.Actionable {
		t.Fatalf("actions did not reflect a satisfied deliverable and the exact current node: %+v", active.Content)
	}
	var seed []byte
	must(t, db.QueryRowContext(ctx, `SELECT action_seed FROM member_notifications WHERE (tenant_id,id)=($1,$2)`, owner.TenantID, active.ID).Scan(&seed))
	revision := afterFinish.SubmissionRevision
	for _, action := range active.Content.Actions {
		if !action.Revision.Valid() || action.Revision != revision || action.NodeID != "review" || action.Attempt != 1 ||
			action.ExpiresAt.Before(mintedAt.Add(4*time.Minute+59*time.Second)) || action.ExpiresAt.After(time.Now().Add(5*time.Minute)) {
			t.Fatalf("action lost its current revision, attempt or five-minute expiry: %+v", action)
		}
		checkNotificationActionToken(t, action, seed, owner, project.ID, item.ID, active.ID)
	}
	if !slices.ContainsFunc(active.Content.Actions, func(action notificationcontract.NotificationAction) bool { return action.Action == "confirm" }) {
		t.Fatalf("unblocked confirmation is missing: %+v", active.Content.Actions)
	}
	marked, err := notifications.MarkMemberNotificationRead(ctx, notificationSubject(owner), active.ID, active.MergeCount)
	must(t, err)
	if marked.ReadAt == nil || marked.Content == nil || len(marked.Content.Actions) != 2 {
		t.Fatalf("read response did not preserve the live CTA projection: %+v", marked)
	}
	index := slices.IndexFunc(active.Content.Actions, func(action notificationcontract.NotificationAction) bool { return action.Action == "return" })
	if index < 0 {
		t.Fatalf("return action is missing: %+v", active.Content.Actions)
	}
	action := active.Content.Actions[index]
	command := workitemcontract.RecordNodeActionInput{Revision: action.Revision, Attempt: action.Attempt, Action: action.Action,
		TargetNodeID: action.TargetNodeID, Reason: "返工"}
	enqueueFrom := func(actor testworld.Actor, key, token string, input workitemcontract.RecordNodeActionInput) (workitemcontract.RecordNodeIntentReceipt, error) {
		return repo.WorkItems.EnqueueRecordNodeNotificationIntent(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID, action.NodeID, key, token, input)
	}
	_, err = enqueueFrom(other, "from-notification", action.Token, command)
	requireViewStatus(t, err, http.StatusNotFound)
	mismatch := command
	mismatch.TargetNodeID = "review"
	_, err = enqueueFrom(owner, "from-notification", action.Token, mismatch)
	requireViewStatus(t, err, http.StatusNotFound)
	parts := strings.Split(action.Token, ".")
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	must(t, err)
	signature[0] ^= 1
	parts[2] = base64.RawURLEncoding.EncodeToString(signature)
	_, err = enqueueFrom(owner, "from-notification", strings.Join(parts, "."), command)
	requireViewStatus(t, err, http.StatusNotFound)
	receipt, err := enqueueFrom(owner, "from-notification", action.Token, command)
	must(t, err)
	beforeWorker, err := repo.WorkItems.RecordNodeSubmissionFlow(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID)
	must(t, err)
	requireNodeState(t, beforeWorker, "review", "active")
	worked, err := nodecomplete.New(platformdb.NewTxManager(db), repo.WorkItems).RunNextRecordNodeIntent(ctx)
	must(t, err)
	if !worked {
		t.Fatal("notification submission was not due")
	}
	replay, err := enqueueFrom(owner, "from-notification", action.Token, command)
	must(t, err)
	if replay != receipt {
		t.Fatalf("closing the node changed the original notification receipt: %+v", replay)
	}
	_, err = enqueueFrom(owner, "second-notification-submission", action.Token, command)
	requireViewStatus(t, err, http.StatusNotFound)
	if stale := read(owner, active.ID); stale.Actionable || len(stale.Content.Actions) != 0 {
		t.Fatalf("old round retained an action after its return: %+v", stale.Content)
	}
}

func checkNotificationActionToken(t *testing.T, action notificationcontract.NotificationAction, seed []byte, actor testworld.Actor,
	projectID, recordID, notificationID string,
) {
	t.Helper()
	parts := strings.Split(action.Token, ".")
	if len(parts) != 3 || parts[0] != "v3" || len(seed) != 32 {
		t.Fatalf("invalid signed notification action envelope: %+v", action)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	must(t, err)
	actual, err := base64.RawURLEncoding.DecodeString(parts[2])
	must(t, err)
	mac := hmac.New(sha256.New, seed)
	mac.Write([]byte("ones.notification.node-intent\x00" + parts[0] + "." + parts[1]))
	if !hmac.Equal(mac.Sum(nil), actual) {
		t.Fatal("notification token signature did not authenticate the payload")
	}
	var claims struct {
		Version        int                                 `json:"version"`
		Purpose        string                              `json:"purpose"`
		TenantID       string                              `json:"tenantId"`
		MemberID       string                              `json:"memberId"`
		NotificationID string                              `json:"notificationId"`
		ProjectID      string                              `json:"projectId"`
		WorkItemID     string                              `json:"workItemId"`
		NodeID         string                              `json:"nodeId"`
		Attempt        int                                 `json:"attempt"`
		Revision       workitemcontract.RecordNodeRevision `json:"revision"`
		Action         string                              `json:"action"`
		TargetNodeID   string                              `json:"targetNodeId"`
		Expires        int64                               `json:"exp"`
	}
	must(t, json.Unmarshal(payload, &claims))
	if claims.Version != 3 || claims.Purpose != "ones.notification.node-intent" || claims.TenantID != actor.TenantID ||
		claims.MemberID != actor.MemberID || claims.NotificationID != notificationID || claims.ProjectID != projectID ||
		claims.WorkItemID != recordID || claims.NodeID != action.NodeID || claims.Attempt != action.Attempt ||
		claims.Revision != action.Revision || claims.Action != action.Action || claims.TargetNodeID != action.TargetNodeID ||
		claims.Expires != action.ExpiresAt.Unix() {
		t.Fatalf("signed claims lost the intended recipient or action scope: %+v", claims)
	}
}

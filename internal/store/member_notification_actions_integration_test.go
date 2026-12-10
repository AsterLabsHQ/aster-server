package store_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/notificationfixture"
)

func TestMemberNotificationActionsUseLiveNodeAuthorizationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo, notifications := store.NewTestNotificationStore(t, db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	store.AttachCrossSpaceForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	owner := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	other := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "通知节点操作")
	must(t, err)
	definition := batchWorkflowMigrationConfiguration()
	definition.Types[0].IsTask, definition.Types[1].IsTask = true, true
	definition.Types[0].FieldBindings[0].WriteRoleIDs = []string{"lead"}
	definition.Types[0].FieldBindings[0].ReadRoleIDs = []string{"lead"}
	definition.Types[0].PlanDeliverables = &store.ProjectPlanDeliverables{Generate: []store.ProjectPlanDeliverableGeneration{{
		ID: "required-task", TargetTypeID: "artifact", Title: "工作项验收材料", RequireCompletion: true,
	}}}
	definition.Types = append(definition.Types, store.ProjectWorkItemType{
		ID: "artifact", Key: "artifact", Name: "审批材料", Visibility: "participants",
		WorkflowIDs: []string{"issue-flow"}, DefaultWorkflowID: "issue-flow",
	})
	review := &definition.Workflows[0].NodeFlow.Nodes[1]
	review.Restricted = true
	review.AssigneeMode = store.NodeAssigneeModeRoleScope
	review.ReturnToNodeIDs = []string{"intake"}
	review.FormID = "evidence-form"
	review.PlanDeliverables = &store.ProjectPlanDeliverables{Generate: []store.ProjectPlanDeliverableGeneration{{
		ID: "required", TargetTypeID: "artifact", Title: "内部审批材料", RequireCompletion: true,
	}}}
	release := publishDefinitionFixture(t, repo, admin, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "通知节点操作", SpaceID: space.ID}, release.Revision)
	must(t, err)
	originSpace, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "通知前置空间")
	must(t, err)
	originRelease := publishDefinitionFixture(t, repo, admin, originSpace.ID, definition)
	originProject, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "通知前置项目", SpaceID: originSpace.ID},
		originRelease.Revision)
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), originSpace.ID, store.CreateCrossSpaceRelationInput{
		Name: "通知节点前置", ReverseName: "通知前置项",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: originSpace.ID, ProjectID: originProject.ID, TypeID: "issue", WorkflowIDs: []string{"issue-flow"}},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: space.ID, ProjectID: project.ID, TypeID: "delivery", WorkflowIDs: []string{"delivery-flow"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), space.ID, relation.ID, relation.Revision)
	must(t, err)
	const direction = store.CrossSpaceSyncSourceToTarget
	grant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, store.CrossSpaceActorForTest(admin), originSpace.ID, relation.ID, direction,
		store.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{"issue-flow"}})
	must(t, err)
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, store.CrossSpaceActorForTest(admin), space.ID, relation.ID, direction, store.CrossSpaceFlowRulesInput{
		Enabled: true, ExpectedGrantRevision: grant.Grant.Revision, Rules: []store.CrossSpaceFlowRule{{
			Name: "审批前置", Mode: store.CrossSpaceFlowPrerequisite,
			Source: store.CrossSpaceFlowSource{Kind: store.CrossSpaceFlowStatusTransition, WorkflowID: "issue-flow", FromStatusID: "reviewing", ToStatusID: "closed"},
			Target: store.CrossSpaceFlowTarget{WorkflowID: "delivery-flow", NodeID: "review"},
		}},
	})
	must(t, err)
	for _, member := range []store.Principal{owner, other} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "节点操作通知记录",
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "qa": {owner.MemberID}},
		Values:          map[string]json.RawMessage{"evidence": json.RawMessage(`"初始验证记录"`)},
	}, "")
	must(t, err)
	intake, err := repo.RecordNodeFlow(ctx, admin, project.ID, item.ID)
	must(t, err)
	flow, err := repo.ActOnRecordNode(ctx, admin, project.ID, item.ID, "intake",
		store.RecordNodeActionInput{Revision: requireNodeState(t, intake, "intake", "active").ActionRevision, Attempt: 1, Action: "confirm"})
	must(t, err)
	for _, member := range []store.Principal{owner, other} {
		must(t, workItemServiceForTest(repo).SetRecordFollower(ctx, workItemActorForTest(member), project.ID, item.ID, "", true))
	}
	_, err = setWorkItemNodeAssignees(repo, ctx, admin, project.ID, item.ID, "review",
		store.SetRecordNodeAssigneesInput{Revision: requireNodeState(t, flow, "review", "active").AssigneeRevision, MemberIDs: []string{owner.MemberID}})
	must(t, err)
	ownerRevision := func() store.RecordNodeRevision {
		t.Helper()
		flow, err := repo.RecordNodeFlow(ctx, owner, project.ID, item.ID)
		must(t, err)
		return requireNodeState(t, flow, "review", "active").ActionRevision
	}
	read := func(actor store.Principal, id string) notificationfixture.MemberNotification {
		t.Helper()
		page, err := notifications.MemberNotifications(ctx, openPlatformSubject(actor), notificationfixture.MemberNotificationQuery{})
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
	var submissionNode store.RecordNode
	submissionActions := func(note notificationfixture.MemberNotification) store.RecordNode {
		t.Helper()
		flow, notification, err := store.NodeSubmissionProjectionForTest(ctx, db, owner, project.ID, item.ID, note)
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
	admit := func(actor store.Principal, node store.RecordNode, values map[string]json.RawMessage, batch bool) error {
		t.Helper()
		return store.AdmitRecordNodeSubmissionForTest(ctx, db, actor, project.ID, item.ID, node.NodeID,
			store.RecordNodeActionInput{Revision: node.SubmissionRevision, Attempt: node.Attempt, Action: "confirm", Values: values}, batch)
	}
	submissionNode = submissionActions(blocked)
	must(t, admit(owner, submissionNode, nil, false))
	must(t, admit(owner, submissionNode, nil, true))
	returnSubmission := store.RecordNodeActionInput{Revision: submissionNode.SubmissionRevision,
		Attempt: submissionNode.Attempt, Action: "return", TargetNodeID: "intake", Reason: "返工"}
	must(t, store.AdmitRecordNodeSubmissionForTest(ctx, db, owner, project.ID, item.ID, submissionNode.NodeID, returnSubmission, false))
	returnSubmission.TargetNodeID = "review"
	requireDomainError(t, store.AdmitRecordNodeSubmissionForTest(ctx, db, owner, project.ID, item.ID, submissionNode.NodeID,
		returnSubmission, false), http.StatusConflict, "invalid_node_return")
	overrideSubmission := store.RecordNodeActionInput{Revision: submissionNode.SubmissionRevision,
		Attempt: submissionNode.Attempt, Action: "override_confirm", Reason: "代办"}
	requireDomainError(t, store.AdmitRecordNodeSubmissionForTest(ctx, db, owner, project.ID, item.ID, submissionNode.NodeID,
		overrideSubmission, false), http.StatusForbidden, "business_line_node_override_forbidden")
	requireDomainError(t, admit(other, submissionNode, nil, false), http.StatusForbidden, "node_assignee_required")
	requireDomainError(t, admit(owner, submissionNode, map[string]json.RawMessage{"evidence": json.RawMessage(`"guessed"`)}, false),
		http.StatusForbidden, "field_write_forbidden")
	requireDomainError(t, admit(owner, submissionNode, map[string]json.RawMessage{"unknown": json.RawMessage(`"guessed"`)}, false),
		http.StatusForbidden, "field_write_forbidden")
	confirm := store.RecordNodeActionInput{Revision: ownerRevision(), Attempt: 1, Action: "confirm"}
	_, err = repo.ActOnRecordNode(ctx, owner, project.ID, item.ID, "review", confirm)
	requireDomainError(t, err, http.StatusConflict, "cross_space_flow_prerequisite_unmet")
	if denied := read(other, ""); denied.Actionable || denied.Content.Link.NodeID != "" || len(denied.Content.Actions) != 0 {
		t.Fatalf("unassigned member received restricted round actions: %+v", denied.Content)
	}
	_, err = repo.ActOnRecordNode(ctx, other, project.ID, item.ID, "review", confirm)
	requireDomainError(t, err, http.StatusForbidden, "node_assignee_required")

	origin, err := createRecordForTest(repo, ctx, admin, originProject.ID, store.CreateRecordInput{TypeID: "issue", Title: "前置任务"}, "")
	must(t, err)
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(admin), originProject.ID, origin.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: project.ID, TargetRecordID: item.ID,
	})
	must(t, err)
	closeArtifact := func(projectID string, artifact store.Record) {
		t.Helper()
		for _, status := range []string{"reviewing", "closed"} {
			artifact, err = updateRecordForTest(repo, ctx, admin, projectID, artifact.ID,
				store.UpdateRecordInput{Revision: artifact.Revision, Status: &status})
			must(t, err)
		}
	}
	closeArtifact(originProject.ID, origin)
	confirm.Revision = ownerRevision()
	_, err = repo.ActOnRecordNode(ctx, owner, project.ID, item.ID, "review", confirm)
	requireDomainError(t, err, http.StatusConflict, "plan_deliverable_incomplete")
	submissionActions(read(owner, blocked.ID))

	plan, err := store.PlanningForTest(repo).RecordPlan(ctx, admin, project.ID, item.ID)
	must(t, err)
	artifactFor := func(bindingID string) store.Record {
		t.Helper()
		for _, row := range plan.Rows {
			for _, generated := range row.GeneratedDeliverables {
				if generated.BindingID == bindingID {
					artifact, err := readWorkItemRecord(repo, ctx, admin, project.ID, generated.RecordID)
					must(t, err)
					return artifact
				}
			}
		}
		t.Fatalf("missing generated deliverable %q", bindingID)
		return store.Record{}
	}
	closeArtifact(project.ID, artifactFor("required"))
	current, err := readWorkItemRecord(repo, ctx, admin, project.ID, item.ID)
	must(t, err)
	current, err = updateRecordForTest(repo, ctx, admin, project.ID, item.ID, store.UpdateRecordInput{
		Revision: current.Revision, Values: map[string]json.RawMessage{"evidence": json.RawMessage("null")},
	})
	must(t, err)
	confirm.Revision = ownerRevision()
	_, err = repo.ActOnRecordNode(ctx, owner, project.ID, item.ID, "review", confirm)
	requireDomainError(t, err, http.StatusBadRequest, "transition_required_field")
	withField := confirm
	withField.Values = map[string]json.RawMessage{"evidence": json.RawMessage(`"由节点负责人补充"`)}
	_, err = repo.ActOnRecordNode(ctx, owner, project.ID, item.ID, "review", withField)
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	submissionActions(read(owner, blocked.ID))
	if missing := submissionActions(read(owner, blocked.ID)); missing.SubmissionRevision != submissionNode.SubmissionRevision {
		t.Fatalf("private required-field presence changed submit revision: %s / %s", submissionNode.SubmissionRevision, missing.SubmissionRevision)
	}
	must(t, admit(owner, submissionNode, nil, false))
	title := "节点操作通知记录改名"
	item, err = updateRecordForTest(repo, ctx, admin, project.ID, item.ID,
		store.UpdateRecordInput{Revision: current.Revision, Title: &title, Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"管理员已补充"`)}})
	must(t, err)
	confirm.Revision = ownerRevision()
	_, err = repo.ActOnRecordNode(ctx, owner, project.ID, item.ID, "review", confirm)
	requireDomainError(t, err, http.StatusConflict, "plan_deliverable_incomplete")
	submissionActions(read(owner, blocked.ID))
	closeArtifact(project.ID, artifactFor("required-task"))
	upstream, err := createRecordForTest(repo, ctx, admin, originProject.ID, store.CreateRecordInput{TypeID: "issue", Title: "工作项结束前置"}, "")
	must(t, err)
	current, err = readWorkItemRecord(repo, ctx, admin, project.ID, item.ID)
	must(t, err)
	_, err = store.PlanningForTest(repo).UpdateCrossProjectPlanDependency(ctx, admin, project.ID, item.ID, store.UpdateCrossProjectPlanDependencyInput{
		TargetID: "record:" + item.ID, Revision: planActivityRevisionFixture(t, repo, admin, project.ID, item.ID, "record:"+item.ID), Kind: "finish_to_finish",
		Predecessor: store.CrossProjectPlanEndpoint{ProjectID: originProject.ID, RootRecordID: upstream.ID, ActivityID: "record:" + upstream.ID},
	})
	must(t, err)
	confirm.Revision = ownerRevision()
	_, err = repo.ActOnRecordNode(ctx, owner, project.ID, item.ID, "review", confirm)
	requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_finish")
	submissionActions(read(owner, blocked.ID))
	_, err = readWorkItemRecord(repo, ctx, owner, originProject.ID, upstream.ID)
	requireStatus(t, err, http.StatusNotFound)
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
	if !slices.ContainsFunc(active.Content.Actions, func(action store.NotificationAction) bool { return action.Action == "confirm" }) {
		t.Fatalf("unblocked confirmation is missing: %+v", active.Content.Actions)
	}
	marked, err := notifications.MarkMemberNotificationRead(ctx, openPlatformSubject(owner), active.ID)
	must(t, err)
	if marked.ReadAt == nil || marked.Content == nil || len(marked.Content.Actions) != 2 {
		t.Fatalf("read response did not preserve the live CTA projection: %+v", marked)
	}
	index := slices.IndexFunc(active.Content.Actions, func(action store.NotificationAction) bool { return action.Action == "return" })
	if index < 0 {
		t.Fatalf("return action is missing: %+v", active.Content.Actions)
	}
	action := active.Content.Actions[index]
	command := store.RecordNodeActionInput{Revision: action.Revision, Attempt: action.Attempt, Action: action.Action,
		TargetNodeID: action.TargetNodeID, Reason: "返工"}
	enqueueFrom := func(actor store.Principal, key, token string, input store.RecordNodeActionInput) (store.RecordNodeIntentReceipt, error) {
		return enqueueWorkItemNodeNotificationIntent(repo, ctx, actor, project.ID, item.ID, action.NodeID, key, token, input)
	}
	_, err = enqueueFrom(other, "from-notification", action.Token, command)
	requireStatus(t, err, http.StatusNotFound)
	mismatch := command
	mismatch.TargetNodeID = "review"
	_, err = enqueueFrom(owner, "from-notification", action.Token, mismatch)
	requireStatus(t, err, http.StatusNotFound)
	parts := strings.Split(action.Token, ".")
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	must(t, err)
	signature[0] ^= 1
	parts[2] = base64.RawURLEncoding.EncodeToString(signature)
	_, err = enqueueFrom(owner, "from-notification", strings.Join(parts, "."), command)
	requireStatus(t, err, http.StatusNotFound)
	receipt, err := enqueueFrom(owner, "from-notification", action.Token, command)
	must(t, err)
	beforeWorker, err := readWorkItemNodeSubmissionFlow(repo, ctx, owner, project.ID, item.ID)
	must(t, err)
	requireNodeState(t, beforeWorker, "review", "active")
	worked, err := runNextWorkItemNodeIntent(repo, ctx)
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
	requireStatus(t, err, http.StatusNotFound)
	if stale := read(owner, active.ID); stale.Actionable || len(stale.Content.Actions) != 0 {
		t.Fatalf("old round retained an action after its return: %+v", stale.Content)
	}
}

func checkNotificationActionToken(t *testing.T, action store.NotificationAction, seed []byte, actor store.Principal,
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
		Version        int                      `json:"version"`
		Purpose        string                   `json:"purpose"`
		TenantID       string                   `json:"tenantId"`
		MemberID       string                   `json:"memberId"`
		NotificationID string                   `json:"notificationId"`
		ProjectID      string                   `json:"projectId"`
		WorkItemID     string                   `json:"workItemId"`
		NodeID         string                   `json:"nodeId"`
		Attempt        int                      `json:"attempt"`
		Revision       store.RecordNodeRevision `json:"revision"`
		Action         string                   `json:"action"`
		TargetNodeID   string                   `json:"targetNodeId"`
		Expires        int64                    `json:"exp"`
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

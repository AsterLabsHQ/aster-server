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
)

func TestMemberNotificationActionsUseLiveNodeAuthorizationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	owner := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	other := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.CreateSpace(ctx, admin, "通知节点操作")
	must(t, err)
	definition := batchWorkflowMigrationConfiguration()
	definition.Types[0].IsTask, definition.Types[1].IsTask = true, true
	definition.Types[0].FieldBindings[0].WriteRoleIDs = []string{"lead"}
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
	originSpace, err := repo.CreateSpace(ctx, admin, "通知前置空间")
	must(t, err)
	originRelease := publishDefinitionFixture(t, repo, admin, originSpace.ID, definition)
	originProject, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "通知前置项目", SpaceID: originSpace.ID},
		originRelease.Revision)
	must(t, err)
	relation, err := repo.CreateCrossSpaceRelation(ctx, admin, originSpace.ID, store.CreateCrossSpaceRelationInput{
		Name: "通知节点前置", ReverseName: "通知前置项",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: originSpace.ID, ProjectID: originProject.ID, TypeID: "issue", WorkflowIDs: []string{"issue-flow"}},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: space.ID, ProjectID: project.ID, TypeID: "delivery", WorkflowIDs: []string{"delivery-flow"}},
	})
	must(t, err)
	relation, err = repo.AcceptCrossSpaceRelation(ctx, admin, space.ID, relation.ID, relation.Revision)
	must(t, err)
	const direction = store.CrossSpaceSyncSourceToTarget
	grant, err := repo.SetCrossSpaceFlowGrant(ctx, admin, originSpace.ID, relation.ID, direction,
		store.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{"issue-flow"}})
	must(t, err)
	_, err = repo.SetCrossSpaceFlowRules(ctx, admin, space.ID, relation.ID, direction, store.CrossSpaceFlowRulesInput{
		Enabled: true, ExpectedGrantRevision: grant.Grant.Revision, Rules: []store.CrossSpaceFlowRule{{
			Name: "审批前置", Mode: store.CrossSpaceFlowPrerequisite,
			Source: store.CrossSpaceFlowSource{Kind: store.CrossSpaceFlowStatusTransition, WorkflowID: "issue-flow", FromStatusID: "reviewing", ToStatusID: "closed"},
			Target: store.CrossSpaceFlowTarget{WorkflowID: "delivery-flow", NodeID: "review"},
		}},
	})
	must(t, err)
	for _, member := range []store.Principal{owner, other} {
		_, err = repo.SetProjectMember(ctx, admin, project.ID, member.MemberID, "editor")
		must(t, err)
	}
	item, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "节点操作通知记录",
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "qa": {owner.MemberID}},
		Values:          map[string]json.RawMessage{"evidence": json.RawMessage(`"初始验证记录"`)},
	}, "")
	must(t, err)
	flow, err := repo.ActOnRecordNode(ctx, admin, project.ID, item.ID, "intake",
		store.RecordNodeActionInput{Revision: item.Revision, Attempt: 1, Action: "confirm"})
	must(t, err)
	for _, member := range []store.Principal{owner, other} {
		must(t, repo.SetRecordFollower(ctx, member, project.ID, item.ID, "", true))
	}
	flow, err = repo.SetRecordNodeAssignees(ctx, admin, project.ID, item.ID, "review",
		store.SetRecordNodeAssigneesInput{Revision: flow.Revision, MemberIDs: []string{owner.MemberID}})
	must(t, err)
	read := func(actor store.Principal, id string) store.MemberNotification {
		t.Helper()
		page, err := repo.MemberNotifications(ctx, actor, store.MemberNotificationQuery{})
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
		return store.MemberNotification{}
	}
	blocked := read(owner, "")
	if !blocked.Actionable || blocked.Content.Link.NodeID != "review" || len(blocked.Content.Actions) != 1 ||
		blocked.Content.Actions[0].Action != "return" || blocked.Content.Actions[0].TargetNodeID != "intake" {
		t.Fatalf("unmet prerequisite should block confirmation but allow legal return: %+v", blocked.Content)
	}
	confirm := store.RecordNodeActionInput{Revision: flow.Revision, Attempt: 1, Action: "confirm"}
	_, err = repo.ActOnRecordNode(ctx, owner, project.ID, item.ID, "review", confirm)
	requireDomainError(t, err, http.StatusConflict, "cross_space_flow_prerequisite_unmet")
	if denied := read(other, ""); denied.Actionable || denied.Content.Link.NodeID != "" || len(denied.Content.Actions) != 0 {
		t.Fatalf("unassigned member received restricted round actions: %+v", denied.Content)
	}
	_, err = repo.ActOnRecordNode(ctx, other, project.ID, item.ID, "review", confirm)
	requireDomainError(t, err, http.StatusForbidden, "node_assignee_required")

	origin, err := repo.CreateRecord(ctx, admin, originProject.ID, store.CreateRecordInput{TypeID: "issue", Title: "前置任务"}, "")
	must(t, err)
	_, err = repo.CreateCrossSpaceRecordLink(ctx, admin, originProject.ID, origin.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: project.ID, TargetRecordID: item.ID,
	})
	must(t, err)
	closeArtifact := func(projectID string, artifact store.Record) {
		t.Helper()
		for _, status := range []string{"reviewing", "closed"} {
			artifact, err = repo.UpdateRecord(ctx, admin, projectID, artifact.ID,
				store.UpdateRecordInput{Revision: artifact.Revision, Status: &status})
			must(t, err)
		}
	}
	closeArtifact(originProject.ID, origin)
	current, err := repo.Record(ctx, admin, project.ID, item.ID)
	must(t, err)
	confirm.Revision = current.Revision
	_, err = repo.ActOnRecordNode(ctx, owner, project.ID, item.ID, "review", confirm)
	requireDomainError(t, err, http.StatusConflict, "plan_deliverable_incomplete")
	if waiting := read(owner, blocked.ID); len(waiting.Content.Actions) != 1 || waiting.Content.Actions[0].Action != "return" {
		t.Fatalf("required deliverable still blocks confirmation after cross-space prerequisite is satisfied: %+v", waiting.Content)
	}

	plan, err := repo.RecordPlan(ctx, admin, project.ID, item.ID)
	must(t, err)
	artifactFor := func(bindingID string) store.Record {
		t.Helper()
		for _, row := range plan.Rows {
			for _, generated := range row.GeneratedDeliverables {
				if generated.BindingID == bindingID {
					artifact, err := repo.Record(ctx, admin, project.ID, generated.RecordID)
					must(t, err)
					return artifact
				}
			}
		}
		t.Fatalf("missing generated deliverable %q", bindingID)
		return store.Record{}
	}
	closeArtifact(project.ID, artifactFor("required"))
	current, err = repo.Record(ctx, admin, project.ID, item.ID)
	must(t, err)
	current, err = repo.UpdateRecord(ctx, admin, project.ID, item.ID, store.UpdateRecordInput{
		Revision: current.Revision, Values: map[string]json.RawMessage{"evidence": json.RawMessage("null")},
	})
	must(t, err)
	confirm.Revision = current.Revision
	_, err = repo.ActOnRecordNode(ctx, owner, project.ID, item.ID, "review", confirm)
	requireDomainError(t, err, http.StatusBadRequest, "transition_required_field")
	withField := confirm
	withField.Values = map[string]json.RawMessage{"evidence": json.RawMessage(`"由节点负责人补充"`)}
	_, err = repo.ActOnRecordNode(ctx, owner, project.ID, item.ID, "review", withField)
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	if missingField := read(owner, blocked.ID); len(missingField.Content.Actions) != 1 || missingField.Content.Actions[0].Action != "return" {
		t.Fatalf("required field without write permission still offered confirmation: %+v", missingField.Content)
	}
	title := "节点操作通知记录改名"
	item, err = repo.UpdateRecord(ctx, admin, project.ID, item.ID,
		store.UpdateRecordInput{Revision: current.Revision, Title: &title, Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"管理员已补充"`)}})
	must(t, err)
	confirm.Revision = item.Revision
	_, err = repo.ActOnRecordNode(ctx, owner, project.ID, item.ID, "review", confirm)
	requireDomainError(t, err, http.StatusConflict, "plan_deliverable_incomplete")
	if pendingTaskArtifact := read(owner, blocked.ID); len(pendingTaskArtifact.Content.Actions) != 1 ||
		pendingTaskArtifact.Content.Actions[0].Action != "return" {
		t.Fatalf("record-level deliverable still allowed completion: %+v", pendingTaskArtifact.Content)
	}
	closeArtifact(project.ID, artifactFor("required-task"))
	upstream, err := repo.CreateRecord(ctx, admin, originProject.ID, store.CreateRecordInput{TypeID: "issue", Title: "工作项结束前置"}, "")
	must(t, err)
	current, err = repo.Record(ctx, admin, project.ID, item.ID)
	must(t, err)
	dependency, err := repo.UpdateCrossProjectPlanDependency(ctx, admin, project.ID, item.ID, store.UpdateCrossProjectPlanDependencyInput{
		TargetID: "record:" + item.ID, Revision: current.Revision, Kind: "finish_to_finish",
		Predecessor: store.CrossProjectPlanEndpoint{ProjectID: originProject.ID, RootRecordID: upstream.ID, ActivityID: "record:" + upstream.ID},
	})
	must(t, err)
	confirm.Revision = dependency.Revision
	_, err = repo.ActOnRecordNode(ctx, owner, project.ID, item.ID, "review", confirm)
	requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_finish")
	if pendingFinish := read(owner, blocked.ID); len(pendingFinish.Content.Actions) != 1 || pendingFinish.Content.Actions[0].Action != "return" {
		t.Fatalf("record-level finish prerequisite still allowed completion: %+v", pendingFinish.Content)
	}
	closeArtifact(originProject.ID, upstream)
	item, err = repo.Record(ctx, admin, project.ID, item.ID)
	must(t, err)
	mintedAt := time.Now().UTC()
	active := read(owner, blocked.ID)
	if len(active.Content.Actions) != 2 || !active.Actionable {
		t.Fatalf("actions did not reflect a satisfied deliverable and the exact current node: %+v", active.Content)
	}
	var seed []byte
	must(t, db.QueryRowContext(ctx, `SELECT action_seed FROM member_notifications WHERE (tenant_id,id)=($1,$2)`, owner.TenantID, active.ID).Scan(&seed))
	for _, action := range active.Content.Actions {
		if action.Revision != item.Revision || action.NodeID != "review" || action.Attempt != 1 ||
			action.ExpiresAt.Before(mintedAt.Add(4*time.Minute+59*time.Second)) || action.ExpiresAt.After(time.Now().Add(5*time.Minute)) {
			t.Fatalf("action lost its current revision, attempt or five-minute expiry: %+v", action)
		}
		checkNotificationActionToken(t, action, seed, owner, project.ID, item.ID, active.ID)
	}
	if !slices.ContainsFunc(active.Content.Actions, func(action store.NotificationAction) bool { return action.Action == "confirm" }) {
		t.Fatalf("unblocked confirmation is missing: %+v", active.Content.Actions)
	}
	marked, err := repo.MarkMemberNotificationRead(ctx, owner, active.ID)
	must(t, err)
	if marked.ReadAt == nil || marked.Content == nil || len(marked.Content.Actions) != 2 {
		t.Fatalf("read response did not preserve the live CTA projection: %+v", marked)
	}
	index := slices.IndexFunc(active.Content.Actions, func(action store.NotificationAction) bool { return action.Action == "return" })
	if index < 0 {
		t.Fatalf("return action is missing: %+v", active.Content.Actions)
	}
	action := active.Content.Actions[index]
	_, err = repo.ActOnRecordNode(ctx, owner, project.ID, item.ID, action.NodeID,
		store.RecordNodeActionInput{Revision: action.Revision, Attempt: action.Attempt, Action: action.Action, TargetNodeID: action.TargetNodeID, Reason: "返工"})
	must(t, err)
	if stale := read(owner, active.ID); stale.Actionable || len(stale.Content.Actions) != 0 {
		t.Fatalf("old round retained an action after its return: %+v", stale.Content)
	}
}

func checkNotificationActionToken(t *testing.T, action store.NotificationAction, seed []byte, actor store.Principal,
	projectID, recordID, notificationID string,
) {
	t.Helper()
	parts := strings.Split(action.Token, ".")
	if len(parts) != 3 || parts[0] != "v1" || len(seed) != 32 {
		t.Fatalf("invalid signed notification action envelope: %+v", action)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	must(t, err)
	actual, err := base64.RawURLEncoding.DecodeString(parts[2])
	must(t, err)
	mac := hmac.New(sha256.New, seed)
	mac.Write([]byte("ones.notification.node-action\x00" + parts[0] + "." + parts[1]))
	if !hmac.Equal(mac.Sum(nil), actual) {
		t.Fatal("notification token signature did not authenticate the payload")
	}
	var claims struct {
		Version        int    `json:"version"`
		Purpose        string `json:"purpose"`
		TenantID       string `json:"tenantId"`
		MemberID       string `json:"memberId"`
		NotificationID string `json:"notificationId"`
		ProjectID      string `json:"projectId"`
		WorkItemID     string `json:"workItemId"`
		NodeID         string `json:"nodeId"`
		Attempt        int    `json:"attempt"`
		Revision       int64  `json:"revision"`
		Action         string `json:"action"`
		TargetNodeID   string `json:"targetNodeId"`
		Expires        int64  `json:"exp"`
	}
	must(t, json.Unmarshal(payload, &claims))
	if claims.Version != 1 || claims.Purpose != "ones.notification.node-action" || claims.TenantID != actor.TenantID ||
		claims.MemberID != actor.MemberID || claims.NotificationID != notificationID || claims.ProjectID != projectID ||
		claims.WorkItemID != recordID || claims.NodeID != action.NodeID || claims.Attempt != action.Attempt ||
		claims.Revision != action.Revision || claims.Action != action.Action || claims.TargetNodeID != action.TargetNodeID ||
		claims.Expires != action.ExpiresAt.Unix() {
		t.Fatalf("signed claims lost the intended recipient or action scope: %+v", claims)
	}
}

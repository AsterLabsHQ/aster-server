package workitem_test

import (
	"os"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestMain(m *testing.M) { os.Exit(pgfixture.Run(m)) }

func personalSub(t *testing.T, tenantID, memberID string) authz.Subject {
	t.Helper()
	sub, err := authz.NewMemberSubject(tenantID, memberID)
	if err != nil {
		t.Fatal(err)
	}
	return sub
}

func personalMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestPersonalNotificationsAssignedNodeMergeDedupAndPreferencesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)

	owner := personalSub(t, schema.DemoTenantID, schema.DemoMemberID)
	alice := personalSub(t, schema.DemoTenantID, "chen")
	bob := personalSub(t, schema.DemoTenantID, "zhou")
	viewer := personalSub(t, schema.DemoTenantID, "lin")

	defActor := func(sub authz.Subject) definitionbiz.Actor { return definitionbiz.Actor{Subject: sub} }
	wiActor := func(sub authz.Subject) workitemmodel.Actor { return workitemmodel.Actor{Subject: sub} }
	inbox := func(sub authz.Subject, kind string) notificationfixture.MemberNotificationPage {
		t.Helper()
		page, err := world.Notifications.MemberNotifications(ctx, sub, notificationfixture.MemberNotificationQuery{Kind: kind})
		personalMust(t, err)
		return page
	}

	space, err := world.Definition.CreateSpace(ctx, defActor(owner), "个人通知测试空间")
	personalMust(t, err)
	restrictedGroup, err := world.Definition.CreateSpaceUserGroup(ctx, defActor(owner), space.ID, identitymodel.CreateTenantPermissionGroupInput{
		Name: "仅管理员可读组", MemberIDs: []string{owner.MemberID()},
	})
	personalMust(t, err)
	def := projectfixture.BatchWorkflowMigrationDefinition()
	def.Workflows[0].NodeFlow.Nodes[1].AssigneeMode = workitemmodel.NodeAssigneeModeDirect
	def.Workflows[0].NodeFlow.Nodes[1].RoleIDs = nil
	def.Roles[0].Multiple = true
	def.Types = append(def.Types, configmodel.ProjectWorkItemType{
		ID: "secret", Key: "secret", Name: "受限事项",
		ReadGroupIDs: []string{restrictedGroup.ID},
		WorkflowIDs:  []string{"issue-flow"}, DefaultWorkflowID: "issue-flow",
	})
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, defActor(owner),
		configmodel.CreateProjectInput{Name: "个人通知项目", SpaceID: space.ID}, def)
	personalMust(t, err)
	for memberID, role := range map[string]string{
		alice.MemberID():  "editor",
		bob.MemberID():    "editor",
		viewer.MemberID(): "viewer",
	} {
		_, err = world.Definition.SetProjectMember(ctx, defActor(owner), project.ID, memberID, role)
		personalMust(t, err)
	}

	// Create an agent member in the project to verify agents never get personal notifications.
	_, err = db.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id,id,kind,name) VALUES ($1,'agent-1','agent','Helper')`, owner.TenantID())
	personalMust(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO project_members (tenant_id,project_id,member_id,role) VALUES ($1,$2,'agent-1','editor')`, owner.TenantID(), project.ID)
	personalMust(t, err)

	// 1. Creation assignment: alice gets work_item_assigned; owner (self) and agent-1 do NOT.
	item, err := world.WorkItems.CreateWorkItem(ctx, wiActor(owner), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID:      "issue",
		Title:       "指派通知测试",
		AssigneeIDs: []string{owner.MemberID(), alice.MemberID(), "agent-1"},
	}, "")
	personalMust(t, err)

	if page := inbox(owner, ""); len(page.Items) != 0 {
		t.Fatalf("self assignment produced notifications: %+v", page)
	}
	var agentNotices int
	personalMust(t, db.QueryRowContext(ctx, `SELECT count(*) FROM member_notifications WHERE (tenant_id,recipient_member_id)=($1,'agent-1')`, owner.TenantID()).Scan(&agentNotices))
	if agentNotices != 0 {
		t.Fatalf("agent received %d personal notifications", agentNotices)
	}
	alicePage := inbox(alice, notificationmodel.WorkItemAssignedKind)
	if len(alicePage.Items) != 1 || alicePage.UnreadCount != 1 || alicePage.Items[0].RecordID != item.ID ||
		alicePage.Items[0].Content == nil || alicePage.Items[0].Content.WorkItem == nil ||
		alicePage.Items[0].Content.WorkItem.Title != "指派通知测试" ||
		alicePage.Items[0].TriggerActor == nil || alicePage.Items[0].TriggerActor.ID != owner.MemberID() {
		t.Fatalf("unexpected work_item_assigned notice: %+v", alicePage)
	}

	// 2. Merge within 10 minutes: unassign then reassign alice -> merges into same header (mergeCount == 2).
	item, err = world.WorkItems.UpdateRecord(ctx, wiActor(owner), project.ID, item.ID, workitemtx.UpdateRecordTxInput{
		Revision: item.Revision, AssigneeIDs: []string{},
	})
	personalMust(t, err)
	item, err = world.WorkItems.UpdateRecord(ctx, wiActor(owner), project.ID, item.ID, workitemtx.UpdateRecordTxInput{
		Revision: item.Revision, AssigneeIDs: []string{alice.MemberID()},
	})
	personalMust(t, err)
	alicePage = inbox(alice, notificationmodel.WorkItemAssignedKind)
	if len(alicePage.Items) != 1 || alicePage.Items[0].MergeCount != 2 {
		t.Fatalf("reassignment within 10 minutes did not merge: %+v", alicePage)
	}

	// 3. Follower + assignee deduplication on one event:
	// Both bob and viewer follow item; owner assigns bob via batch update.
	// bob gets ONLY work_item_assigned (not followed_work_item); viewer gets followed_work_item.
	personalMust(t, world.WorkItems.SetRecordFollower(ctx, wiActor(bob), project.ID, item.ID, "", true))
	personalMust(t, world.WorkItems.SetRecordFollower(ctx, wiActor(viewer), project.ID, item.ID, "", true))
	current, err := world.WorkItems.Record(ctx, wiActor(owner), project.ID, item.ID)
	personalMust(t, err)
	batchInput := workitemmodel.RecordBatchUpdateInput{
		ExpectedConfigRevision: 1,
		Items:                  []workitemmodel.RecordBatchUpdateItem{{ID: item.ID, Revision: current.WorkItemRevision}},
		AssigneeIDs:            &workitemmodel.RecordBatchAssigneeChange{Set: []string{alice.MemberID(), bob.MemberID()}},
	}
	preview, err := world.WorkItems.PreviewRecordBatchUpdate(ctx, wiActor(owner), project.ID, batchInput)
	personalMust(t, err)
	batchInput.PreviewHash = preview.PreviewHash
	_, err = world.WorkItems.ApplyRecordBatchUpdate(ctx, wiActor(owner), project.ID, batchInput)
	personalMust(t, err)

	bobAll := inbox(bob, "")
	if len(bobAll.Items) != 1 || bobAll.Items[0].Kind != notificationmodel.WorkItemAssignedKind {
		t.Fatalf("follower+assignee bob should get only work_item_assigned, got: %+v", bobAll)
	}
	viewerAll := inbox(viewer, "")
	if len(viewerAll.Items) != 1 || viewerAll.Items[0].Kind != "followed_work_item" {
		t.Fatalf("plain follower viewer should get followed_work_item, got: %+v", viewerAll)
	}

	// 4. work_item_node_assigned:
	// (a) initial node activation notifies role-linked handler (not self)
	// (b) adding handler to an ALREADY-active node via SetRecordNodeAssignees notifies them (and deduplicates follower)
	// (c) adding handler via roles_changed to an already-active role_linked node notifies them
	nodeItem, err := world.WorkItems.CreateWorkItem(ctx, wiActor(owner), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID:          "delivery",
		Title:           "节点处理测试",
		RoleAssignments: map[string][]string{"lead": {alice.MemberID()}},
	}, "")
	personalMust(t, err)
	aliceNodePage := inbox(alice, notificationmodel.WorkItemNodeAssignedKind)
	if len(aliceNodePage.Items) != 1 || aliceNodePage.Items[0].RecordID != nodeItem.ID ||
		aliceNodePage.Items[0].Content == nil || aliceNodePage.Items[0].Content.Node == nil ||
		aliceNodePage.Items[0].Content.Node.NodeID != "intake" || !aliceNodePage.Items[0].Actionable {
		t.Fatalf("initial active node did not notify handler cleanly: %+v", aliceNodePage)
	}

	// Adding bob to the role of an ALREADY-active role_linked node (intake) notifies bob (not alice again).
	nodeItem, err = world.WorkItems.UpdateRecord(ctx, wiActor(owner), project.ID, nodeItem.ID, workitemtx.UpdateRecordTxInput{
		Revision:        nodeItem.Revision,
		RoleAssignments: map[string][]string{"lead": {alice.MemberID(), bob.MemberID()}},
	})
	personalMust(t, err)
	if bobIntake := inbox(bob, notificationmodel.WorkItemNodeAssignedKind); len(bobIntake.Items) != 1 || bobIntake.Items[0].Content.Node == nil ||
		bobIntake.Items[0].Content.Node.NodeID != "intake" {
		t.Fatalf("adding role member to active role_linked node did not notify bob: %+v", bobIntake)
	}
	if aliceAgain := inbox(alice, notificationmodel.WorkItemNodeAssignedKind); len(aliceAgain.Items) != 1 || aliceAgain.Items[0].MergeCount != 1 {
		t.Fatalf("existing handler alice was notified again on role addition: %+v", aliceAgain)
	}

	// Activate review node (direct mode) with no assignees yet; then add bob who also follows nodeItem.
	flow, err := world.Nodes.RecordNodeFlow(ctx, wiActor(alice), project.ID, nodeItem.ID)
	personalMust(t, err)
	intakeIdx := slices.IndexFunc(flow.Nodes, func(n configmodel.RecordNode) bool { return n.NodeID == "intake" })
	_, err = world.Nodes.ActOnRecordNode(ctx, wiActor(alice), project.ID, nodeItem.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: flow.Nodes[intakeIdx].ActionRevision, Attempt: flow.Nodes[intakeIdx].Attempt, Action: "confirm",
	})
	personalMust(t, err)
	personalMust(t, world.WorkItems.SetRecordFollower(ctx, wiActor(bob), project.ID, nodeItem.ID, "", true))
	// A node revision belongs to the member who read it.
	flow, err = world.Nodes.RecordNodeFlow(ctx, wiActor(owner), project.ID, nodeItem.ID)
	personalMust(t, err)
	reviewIdx := slices.IndexFunc(flow.Nodes, func(n configmodel.RecordNode) bool { return n.NodeID == "review" })
	_, err = world.WorkItems.SetRecordNodeAssignees(ctx, wiActor(owner), project.ID, nodeItem.ID, "review", workitemmodel.SetRecordNodeAssigneesInput{
		Revision: flow.Nodes[reviewIdx].AssigneeRevision, MemberIDs: []string{bob.MemberID()},
	})
	personalMust(t, err)
	bobNodePage := inbox(bob, notificationmodel.WorkItemNodeAssignedKind)
	if len(bobNodePage.Items) != 2 || !slices.ContainsFunc(bobNodePage.Items, func(n notificationfixture.MemberNotification) bool {
		return n.Content != nil && n.Content.Node != nil && n.Content.Node.NodeID == "review"
	}) {
		t.Fatalf("adding handler to active node did not notify bob: %+v", bobNodePage)
	}
	if bobFollowed := inbox(bob, "followed_work_item"); len(bobFollowed.Items) != 0 {
		t.Fatalf("bob received duplicate followed_work_item alongside work_item_node_assigned: %+v", bobFollowed)
	}

	// 5. No read access:
	// (a) At write time: assigning alice (not in restrictedGroup) to a secret type writes 0 receipts.
	secretItem, err := world.WorkItems.CreateWorkItem(ctx, wiActor(owner), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID:      "secret",
		Title:       "不可读工作项",
		AssigneeIDs: []string{alice.MemberID()},
	}, "")
	personalMust(t, err)
	var secretReceipts int
	personalMust(t, db.QueryRowContext(ctx, `SELECT count(*) FROM member_personal_notifications
		WHERE (tenant_id,project_id,record_id,recipient_member_id)=($1,$2,$3,$4)`,
		owner.TenantID(), project.ID, secretItem.ID, alice.MemberID()).Scan(&secretReceipts))
	if secretReceipts != 0 {
		t.Fatalf("unreadable member received %d personal receipts", secretReceipts)
	}
	// (b) At read time: removing bob from project hides earlier notices.
	// A member can leave only without open work.
	for _, id := range []string{item.ID, nodeItem.ID} {
		held, err := world.WorkItems.Record(ctx, wiActor(owner), project.ID, id)
		personalMust(t, err)
		input := workitemtx.UpdateRecordTxInput{Revision: held.Revision, AssigneeIDs: []string{alice.MemberID()}}
		if id == nodeItem.ID {
			input.AssigneeIDs, input.RoleAssignments = nil, map[string][]string{"lead": {alice.MemberID()}}
		}
		_, err = world.WorkItems.UpdateRecord(ctx, wiActor(owner), project.ID, id, input)
		personalMust(t, err)
	}
	flow, err = world.Nodes.RecordNodeFlow(ctx, wiActor(owner), project.ID, nodeItem.ID)
	personalMust(t, err)
	_, err = world.WorkItems.SetRecordNodeAssignees(ctx, wiActor(owner), project.ID, nodeItem.ID, "review", workitemmodel.SetRecordNodeAssigneesInput{
		Revision: flow.Nodes[reviewIdx].AssigneeRevision, MemberIDs: []string{},
	})
	personalMust(t, err)
	if before := inbox(bob, notificationmodel.WorkItemNodeAssignedKind); len(before.Items) != 2 {
		t.Fatalf("notices before removal: %+v", before)
	}
	personalMust(t, world.Definition.RemoveProjectMember(ctx, defActor(owner), project.ID, bob.MemberID()))
	if bobHidden := inbox(bob, ""); len(bobHidden.Items) != 0 || bobHidden.UnreadCount != 0 {
		t.Fatalf("removed member still saw personal notifications: %+v", bobHidden)
	}

	// 6. Preferences: muted project suppresses assigned/followed, but a mention is still delivered.
	_, err = world.Notifications.UpdateMemberNotificationPreferences(ctx, alice, notificationfixture.UpdatePreferencesInput{
		ExpectedRevision: 0, MutedKinds: []string{}, MutedProjectIDs: []string{project.ID},
	})
	personalMust(t, err)

	mutedItem, err := world.WorkItems.CreateWorkItem(ctx, wiActor(owner), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID:      "issue",
		Title:       "静音项目工作项",
		AssigneeIDs: []string{alice.MemberID()},
	}, "")
	personalMust(t, err)
	if afterMute := inbox(alice, notificationmodel.WorkItemAssignedKind); len(afterMute.Items) != 1 {
		t.Fatalf("muted project still delivered work_item_assigned: %+v", afterMute)
	}

	_, err = world.WorkItems.CreateRecordComment(ctx, wiActor(owner), project.ID, mutedItem.ID, workitemfixture.CreateRecordCommentInput{
		Body:             "请查看静音项目中的提及",
		MentionMemberIDs: []string{alice.MemberID()},
	}, "")
	personalMust(t, err)
	mentions := inbox(alice, "comment_mention")
	if len(mentions.Items) != 1 || mentions.Items[0].RecordID != mutedItem.ID {
		t.Fatalf("comment_mention was suppressed in a muted project: %+v", mentions)
	}

	// 7. A muted kind in a project that is not muted.
	_, err = world.Notifications.UpdateMemberNotificationPreferences(ctx, alice, notificationfixture.UpdatePreferencesInput{
		ExpectedRevision: 1, MutedKinds: []string{notificationmodel.WorkItemAssignedKind}, MutedProjectIDs: []string{},
	})
	personalMust(t, err)
	_, err = world.WorkItems.CreateWorkItem(ctx, wiActor(owner), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID:      "issue",
		Title:       "静音指派通知的工作项",
		AssigneeIDs: []string{alice.MemberID()},
	}, "")
	personalMust(t, err)
	if afterCatOff := inbox(alice, notificationmodel.WorkItemAssignedKind); len(afterCatOff.Items) != 1 {
		t.Fatalf("the muted kind was delivered: %+v", afterCatOff)
	}
}

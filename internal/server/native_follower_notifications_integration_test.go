package server_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestFollowerNotificationLifecycleAndLiveVisibilityOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	notifications := repo.Notifications
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	viewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	admin := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "关注通知空间")
	must(t, err)
	definition := projectfixture.BatchWorkflowMigrationDefinition()
	release := publishViewFixtureTemplate(t, repo, owner, space.ID, definition)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{
		Name: "关注通知项目", SpaceID: space.ID,
	}, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, admin.MemberID, "admin")
	must(t, err)
	item, err := createAPITestRecord(t, repo.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "改名前"}, "")
	must(t, err)
	for _, member := range []testworld.Actor{owner, admin, viewer} {
		must(t, repo.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, member), project.ID, item.ID, "", true))
	}
	inbox := func(member testworld.Actor) notificationfixture.MemberNotificationPage {
		t.Helper()
		page, err := notifications.MemberNotifications(ctx, notificationSubject(member), notificationfixture.MemberNotificationQuery{})
		must(t, err)
		return page
	}
	findNotice := func(page notificationfixture.MemberNotificationPage, eventType string) notificationfixture.MemberNotification {
		t.Helper()
		index := slices.IndexFunc(page.Items, func(item notificationfixture.MemberNotification) bool {
			return item.Kind == "followed_work_item" && item.EventType == eventType
		})
		if index < 0 || page.Items[index].Content == nil {
			t.Fatalf("missing notice for %s: %+v", eventType, page)
		}
		return page.Items[index]
	}
	title := "账号工单私有标题"
	item, err = updateAPITestRecord(t, repo.WorkItems, ctx, owner, project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision, Title: &title})
	must(t, err)
	if page := inbox(viewer); len(page.Items) != 0 {
		t.Fatalf("plain update sent a follower notice: %+v", page)
	}
	status := "reviewing"
	item, err = updateAPITestRecord(t, repo.WorkItems, ctx, owner, project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision, Status: &status})
	must(t, err)
	stateNotice := findNotice(inbox(viewer), "work_item.status_changed")
	if stateNotice.Content.Link == nil || stateNotice.Content.Link.WorkItemID != item.ID || stateNotice.Actionable {
		t.Fatalf("status notice lost normal target or exposed unexpected action: %+v", stateNotice)
	}
	if change := stateNotice.Content.StatusChange; change == nil || change.PreviousStatus == "" || change.PreviousStatusName == "" ||
		change.Status != status || change.StatusName == "" || change.StatusName == change.PreviousStatusName ||
		stateNotice.Content.WorkItem == nil || stateNotice.Content.WorkItem.Title != title {
		t.Fatalf("status notice cannot be written in another language: %+v", stateNotice.Content)
	}
	item, err = updateAPITestRecord(t, repo.WorkItems, ctx, owner, project.ID, item.ID,
		workitemtx.UpdateRecordTxInput{Revision: item.Revision, AssigneeIDs: []string{owner.MemberID}})
	must(t, err)
	if assigned := findNotice(inbox(viewer), "work_item.assignees_changed"); assigned.Content.StatusChange != nil || assigned.Content.WorkItem == nil {
		t.Fatalf("assignee notice kept the older status change: %+v", assigned.Content)
	}

	_, err = db.ExecContext(ctx, `ALTER TABLE member_follower_notifications ADD CONSTRAINT reject_follower_comment_for_test
		CHECK (event_type<>'work_item.comment_created') NOT VALID`)
	must(t, err)
	commentInput := workitemfixture.CreateRecordCommentInput{Body: "关注者的新评论"}
	if _, err := repo.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, commentInput, "followed-comment"); err == nil {
		t.Fatal("comment committed when follower notification insert failed")
	}
	comments, err := repo.WorkItems.RecordComments(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, workitemfixture.RecordPageQuery{})
	must(t, err)
	if len(comments.Items) != 0 {
		t.Fatalf("failed follower notification left a comment: %+v", comments)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_follower_notifications DROP CONSTRAINT reject_follower_comment_for_test`)
	must(t, err)
	comment, err := repo.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, commentInput, "followed-comment")
	must(t, err)
	replay, err := repo.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, commentInput, "followed-comment")
	must(t, err)
	page := inbox(viewer)
	commentNotice := findNotice(page, "work_item.comment_created")
	if len(page.Items) != 1 || commentNotice.ID != stateNotice.ID || commentNotice.MergeCount != 3 ||
		replay.ID != comment.ID || commentNotice.Content.Link == nil || commentNotice.Content.Link.CommentID != comment.ID {
		t.Fatalf("comment link or idempotency incorrect: %+v", page)
	}
	must(t, repo.WorkItems.DeleteRecordComment(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, comment.ID, comment.Revision))
	commentNotice = findNotice(inbox(viewer), "work_item.comment_created")
	if commentNotice.Content.Link == nil || commentNotice.Content.Link.CommentID != "" {
		t.Fatalf("deleted comment retained an active link: %+v", commentNotice)
	}

	item, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, lifecycleFixtureRevision(t, repo, owner, project.ID, item.ID), true)
	must(t, err)
	archived := findNotice(inbox(viewer), "work_item.archived")
	if archived.Content.Link == nil || !archived.Content.Link.Archived || archived.Content.Link.RecycleBin {
		t.Fatalf("archive notice lacks archive navigation: %+v", archived)
	}
	item, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, lifecycleFixtureRevision(t, repo, owner, project.ID, item.ID), false)
	must(t, err)
	restored := findNotice(inbox(viewer), "work_item.restored")
	if restored.Content.Link == nil || restored.Content.Link.Archived {
		t.Fatalf("restored notice lacks active navigation: %+v", restored)
	}
	must(t, repo.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, lifecycleFixtureRevision(t, repo, owner, project.ID, item.ID)))
	page = inbox(viewer)
	deleted := findNotice(page, "work_item.deleted")
	if len(page.Items) != 1 || page.UnreadCount != 1 || deleted.RecordID != "" || deleted.Content.Link != nil ||
		deleted.Content.WorkItem != nil || strings.Contains(deleted.Content.Title, title) {
		t.Fatalf("deleted record details leaked to a follower without recycle access: %+v", page)
	}
	marked, err := notifications.MarkMemberNotificationRead(ctx, notificationSubject(viewer), deleted.ID, deleted.MergeCount)
	must(t, err)
	if marked.ReadAt == nil || marked.RecordID != "" || marked.Content == nil || marked.Content.Link != nil {
		t.Fatalf("mark-read disagreed with the live deletion projection: %+v", marked)
	}
	adminDeletion := findNotice(inbox(admin), "work_item.deleted")
	if adminDeletion.Content.Link == nil || !adminDeletion.Content.Link.RecycleBin || adminDeletion.Content.Link.WorkItemID != item.ID ||
		adminDeletion.RecordID != item.ID || !strings.Contains(adminDeletion.Content.Title, title) {
		t.Fatalf("recycle-capable follower lost its target: %+v", adminDeletion)
	}
	restoredRecord, err := repo.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, recycleFixtureRevision(t, repo, owner, project.ID, item.ID))
	must(t, err)
	findNotice(inbox(viewer), "work_item.recovered")
	if page := inbox(owner); len(page.Items) != 0 {
		t.Fatalf("operator received own follower notices: %+v", page)
	}

	definition.Types[1].Visibility = "participants"
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, owner), project.ID, definition)
	must(t, err)
	if page := inbox(viewer); len(page.Items) != 0 || page.UnreadCount != 0 {
		t.Fatalf("audience loss did not hide earlier notices: %+v", page)
	}
	_, err = notifications.MarkMemberNotificationRead(ctx, notificationSubject(viewer), stateNotice.ID, stateNotice.MergeCount)
	requireDomainError(t, err, http.StatusNotFound, "member_notification_not_found")
	var before, after int
	viewerNoticeCount := `SELECT count(*) FROM member_follower_notifications WHERE (tenant_id,project_id,record_id,recipient_member_id)=($1,$2,$3,$4)`
	must(t, db.QueryRowContext(ctx, viewerNoticeCount, owner.TenantID, project.ID, item.ID, viewer.MemberID).Scan(&before))
	status = "closed"
	if !restoredRecord.Revision.Valid() {
		t.Fatalf("recovery omitted its scoped work item revision: %+v", restoredRecord)
	}
	current, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID)
	must(t, err)
	_, err = repo.WorkItems.UpdateWorkItem(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, workitemmodel.UpdateWorkItemInput{Revision: current.WorkItemRevision,
		Status: &status,
	})
	must(t, err)
	must(t, db.QueryRowContext(ctx, viewerNoticeCount, owner.TenantID, project.ID, item.ID, viewer.MemberID).Scan(&after))
	if before != after {
		t.Fatalf("new notices queued after audience loss: before=%d after=%d", before, after)
	}
}

func TestFollowerNotificationNodeEventsRespectRestrictionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	notifications := repo.Notifications
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	viewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	reviewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	admin := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "节点关注通知")
	must(t, err)
	definition := projectfixture.BatchWorkflowMigrationDefinition()
	definition.Workflows[0].NodeFlow.Nodes[0].Restricted = true
	definition.Workflows[0].NodeFlow.Nodes[1].ReturnToNodeIDs = []string{"intake"}
	definition.Workflows[0].NodeFlow.Nodes[1].AssigneeMode = workitemmodel.NodeAssigneeModeRoleScope
	definition.Types[0].RoleIDs = append(definition.Types[0].RoleIDs, "observer")
	definition.Roles = append(definition.Roles, configmodel.ProjectRoleDefinition{ID: "observer", Key: "observer", Name: "观察者"})
	release := publishViewFixtureTemplate(t, repo, owner, space.ID, definition)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{Name: "节点关注项目", SpaceID: space.ID}, release)
	must(t, err)
	for member, role := range map[string]string{viewer.MemberID: "viewer", reviewer.MemberID: "editor", admin.MemberID: "admin"} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, member, role)
		must(t, err)
	}
	item, err := createAPITestRecord(t, repo.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "节点关注事项",
		RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "qa": {reviewer.MemberID}},
	}, "")
	must(t, err)
	for _, member := range []testworld.Actor{viewer, reviewer, admin} {
		must(t, repo.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, member), project.ID, item.ID, "", true))
	}
	item, err = updateAPITestRecord(t, repo.WorkItems, ctx, owner, project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
		RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "qa": {reviewer.MemberID}, "observer": {admin.MemberID}},
	})
	must(t, err)
	counts := func(member testworld.Actor, eventType string) []notificationfixture.MemberNotification {
		t.Helper()
		page, err := notifications.MemberNotifications(ctx, notificationSubject(member), notificationfixture.MemberNotificationQuery{})
		must(t, err)
		return slices.DeleteFunc(page.Items, func(item notificationfixture.MemberNotification) bool { return item.EventType != eventType })
	}
	if notices := counts(viewer, "work_item.roles_changed"); len(notices) != 0 {
		t.Fatalf("role unrelated to node assignments produced notice: %+v", notices)
	}
	flow, err := repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, "intake",
		workitemmodel.RecordNodeActionInput{Revision: automationNodeActionRevision(t, repo, owner, project.ID, item.ID, "intake"), Attempt: 1, Action: "confirm"})
	must(t, err)
	for _, candidate := range []struct {
		member testworld.Actor
		nodeID string
	}{{viewer, ""}, {admin, "intake"}} {
		notices := counts(candidate.member, "work_item.node_completed")
		if len(notices) != 1 || notices[0].Content == nil || notices[0].Content.Link == nil ||
			notices[0].Content.Link.NodeID != candidate.nodeID {
			t.Fatalf("node metadata violated recipient authorization: %+v", notices)
		}
	}
	flow, err = repo.WorkItems.SetRecordNodeAssignees(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, "review", workitemmodel.SetRecordNodeAssigneesInput{
		Revision: automationNodeAssigneeRevision(t, repo, owner, project.ID, item.ID, "review"), MemberIDs: []string{reviewer.MemberID},
	})
	must(t, err)
	if notices := counts(viewer, "work_item.node_assignees_changed"); len(notices) != 1 {
		t.Fatalf("manual node assignment did not notify: %+v", notices)
	}
	flow, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, reviewer), project.ID, item.ID, "review",
		workitemmodel.RecordNodeActionInput{Revision: automationNodeActionRevision(t, repo, reviewer, project.ID, item.ID, "review"), Attempt: 1, Action: "return", TargetNodeID: "intake", Reason: "返工"})
	must(t, err)
	if notices := counts(viewer, "work_item.node_returned"); len(notices) != 1 || notices[0].Content.Link.NodeID != "review" ||
		notices[0].Content.Link.NodeAttempt != 1 {
		t.Fatalf("return event lost its exact node attempt: %+v", notices)
	}
	if notices := counts(reviewer, "work_item.node_returned"); len(notices) != 0 {
		t.Fatalf("node operator received their own notice: %+v", notices)
	}
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, owner, project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: flow.Revision,
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "qa": {reviewer.MemberID}, "observer": {admin.MemberID}},
	})
	must(t, err)
	if notices := counts(viewer, "work_item.roles_changed"); len(notices) != 1 {
		t.Fatalf("changed effective role-linked roster did not notify: %+v", notices)
	}
}

func TestFollowerNotificationRoleScopeUsesPriorAudienceOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	notifications := repo.Notifications
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	removed := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	follower := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "角色范围关注通知")
	must(t, err)
	definition := projectfixture.BatchWorkflowMigrationDefinition()
	definition.Types[0].Visibility = "participants"
	definition.Workflows[0].NodeFlow.Nodes[1].AssigneeMode = workitemmodel.NodeAssigneeModeRoleScope
	release := publishViewFixtureTemplate(t, repo, owner, space.ID, definition)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{Name: "角色范围关注项目", SpaceID: space.ID}, release)
	must(t, err)
	for _, member := range []testworld.Actor{removed, follower} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	item, err := createAPITestRecord(t, repo.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "仅参与者可见",
		RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "qa": {removed.MemberID, follower.MemberID}},
	}, "")
	must(t, err)
	flow, err := repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, "intake",
		workitemmodel.RecordNodeActionInput{Revision: automationNodeActionRevision(t, repo, owner, project.ID, item.ID, "intake"), Attempt: 1, Action: "confirm"})
	must(t, err)
	flow, err = repo.WorkItems.SetRecordNodeAssignees(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, "review",
		workitemmodel.SetRecordNodeAssigneesInput{Revision: automationNodeAssigneeRevision(t, repo, owner, project.ID, item.ID, "review"), MemberIDs: []string{removed.MemberID}})
	must(t, err)
	if !slices.ContainsFunc(flow.Nodes, func(node configmodel.RecordNode) bool {
		return node.NodeID == "review" && slices.Equal(node.AssigneeIDs, []string{removed.MemberID})
	}) {
		t.Fatalf("test needs a live node owner before role removal: %+v", flow.Nodes)
	}
	for _, member := range []testworld.Actor{removed, follower} {
		must(t, repo.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, member), project.ID, item.ID, "", true))
	}
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, owner, project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: flow.Revision,
		RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "qa": {follower.MemberID}},
	})
	must(t, err)
	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, removed), project.ID, item.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	page, err := notifications.MemberNotifications(ctx, notificationSubject(follower), notificationfixture.MemberNotificationQuery{})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].EventType != "work_item.roles_changed" || page.Items[0].RecordID != item.ID {
		t.Fatalf("remaining follower missed removal of the then-visible node owner: %+v", page)
	}
	var notices int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM member_follower_notifications
		WHERE (tenant_id,project_id,record_id,recipient_member_id)=($1,$2,$3,$4)`,
		owner.TenantID, project.ID, item.ID, removed.MemberID).Scan(&notices))
	if notices != 0 {
		t.Fatalf("queued %d notices for the removed member after loss of visibility", notices)
	}
}

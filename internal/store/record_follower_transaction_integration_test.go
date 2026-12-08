package store_test

import (
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/notificationfixture"
)

func TestRecordFollowerNotificationsCommitWithWorkItem(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo, notifications := store.NewTestNotificationStore(t, db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	follower := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	assignee := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "关注通知事务")
	must(t, err)
	release := publishDefinitionFixture(t, repo, admin, space.ID, store.ProjectDefinition{
		Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "delivery", Key: "delivery", Name: "交付事项"},
			{ID: "private", Key: "private", Name: "参与者事项", Visibility: "participants", RoleIDs: []string{"reviewer"}},
		},
		Roles: []store.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "审核人"}},
	})
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "事务验证", SpaceID: space.ID,
	}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, follower.MemberID, "viewer")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, assignee.MemberID, "editor")
	must(t, err)
	record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "交付计划"}, "")
	must(t, err)
	for range 2 {
		must(t, workItemServiceForTest(repo).SetRecordFollower(ctx, workItemActorForTest(follower), project.ID, record.ID, "", true))
	}
	var followAudit, followPublic int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE audit.details->>'memberId'=$4 AND audit.actor_member_id=$4),
		count(*) FILTER (WHERE outbox.customer_visible AND outbox.customer_payload->'data'='{}'::jsonb)
		FROM audit_events audit JOIN event_outbox outbox ON outbox.event_id=audit.id
		WHERE (audit.tenant_id,audit.project_id,audit.resource_id)=($1,$2,$3) AND audit.event_type='work_item.followed'`,
		admin.TenantID, project.ID, record.ID, follower.MemberID).Scan(&followAudit, &followPublic))
	if followAudit != 1 || followPublic != 1 {
		t.Fatalf("follow must record one private membership change and one public signal: audit=%d outbox=%d", followAudit, followPublic)
	}

	_, err = db.ExecContext(ctx, `ALTER TABLE member_notifications ADD CONSTRAINT reject_follower_notice
		CHECK (kind<>'followed_work_item') NOT VALID`)
	must(t, err)
	change := store.UpdateRecordInput{Revision: record.Revision, AssigneeIDs: []string{assignee.MemberID}}
	if _, err := updateRecordForTest(repo, ctx, admin, project.ID, record.ID, change); err == nil {
		t.Fatal("an inbox write failure did not roll back the work item update")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_notifications DROP CONSTRAINT reject_follower_notice`)
	must(t, err)
	unchanged, err := readWorkItemRecord(repo, ctx, admin, project.ID, record.ID)
	must(t, err)
	if unchanged.Revision != record.Revision || !slices.Equal(unchanged.AssigneeIDs, record.AssigneeIDs) {
		t.Fatalf("work item update escaped the rolled back transaction: %+v", unchanged)
	}
	var attempts int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events
		WHERE (tenant_id,project_id,resource_id)=($1,$2,$3) AND event_type='work_item.assignees_changed'`,
		admin.TenantID, project.ID, record.ID).Scan(&attempts))
	if attempts != 0 {
		t.Fatalf("assignment event escaped the rolled back transaction: %d", attempts)
	}
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, record.ID, change)
	must(t, err)
	page, err := notifications.MemberNotifications(ctx, openPlatformSubject(follower), notificationfixture.MemberNotificationQuery{})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].Kind != "followed_work_item" || page.Items[0].RecordID != record.ID {
		t.Fatalf("retry did not commit one follower notification: %+v", page)
	}
	for range 2 {
		must(t, workItemServiceForTest(repo).SetRecordFollower(ctx, workItemActorForTest(follower), project.ID, record.ID, "", false))
	}
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events
		WHERE (tenant_id,project_id,resource_id)=($1,$2,$3) AND event_type='work_item.unfollowed'`,
		admin.TenantID, project.ID, record.ID).Scan(&attempts))
	if attempts != 1 {
		t.Fatalf("unfollowing twice produced %d events", attempts)
	}

	private, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "private", Title: "参与者事项", RoleAssignments: map[string][]string{"reviewer": {assignee.MemberID}},
	}, "")
	must(t, err)
	must(t, workItemServiceForTest(repo).SetRecordFollower(ctx, workItemActorForTest(assignee), project.ID, private.ID, "", true))
	revoked, err := updateRecordForTest(repo, ctx, admin, project.ID, private.ID, store.UpdateRecordInput{
		Revision: private.Revision, AssigneeIDs: []string{admin.MemberID}, RoleAssignments: map[string][]string{},
	})
	must(t, err)
	countPrivateNotices := func() int {
		t.Helper()
		var count int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM member_follower_notifications
			WHERE (tenant_id,project_id,record_id,recipient_member_id)=($1,$2,$3,$4)`,
			admin.TenantID, project.ID, private.ID, assignee.MemberID).Scan(&count))
		return count
	}
	if count := countPrivateNotices(); count != 0 {
		t.Fatalf("combined change dispatched using the previous role assignments: %d", count)
	}
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, private.ID, store.UpdateRecordInput{
		Revision: revoked.Revision, AssigneeIDs: []string{}, RoleAssignments: map[string][]string{"reviewer": {assignee.MemberID}},
	})
	must(t, err)
	if count := countPrivateNotices(); count != 1 {
		t.Fatalf("combined change missed the reader added by the new role assignments: %d", count)
	}
}

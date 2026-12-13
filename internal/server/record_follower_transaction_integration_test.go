package server_test

import (
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordFollowerNotificationsCommitWithWorkItem(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	notifications := world.Notifications
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	follower := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	assignee := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "关注通知事务")
	must(t, err)
	release := publishAPITestTemplate(t, world, admin, space.ID, configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "delivery", Key: "delivery", Name: "交付事项"},
			{ID: "private", Key: "private", Name: "参与者事项", Visibility: "participants", RoleIDs: []string{"reviewer"}},
		},
		Roles: []configmodel.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "审核人"}},
	})
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{
		Name: "事务验证", SpaceID: space.ID,
	}, release)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, follower.MemberID, "viewer")
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, assignee.MemberID, "editor")
	must(t, err)
	record, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "交付计划"}, "")
	must(t, err)
	for range 2 {
		must(t, world.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, follower), project.ID, record.ID, "", true))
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
	change := workitemtx.UpdateRecordTxInput{Revision: record.Revision, AssigneeIDs: []string{assignee.MemberID}}
	if _, err := updateAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, record.ID, change); err == nil {
		t.Fatal("an inbox write failure did not roll back the work item update")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_notifications DROP CONSTRAINT reject_follower_notice`)
	must(t, err)
	unchanged, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID)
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
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, record.ID, change)
	must(t, err)
	page, err := notifications.MemberNotifications(ctx, identityTestSubject(t, follower), notificationfixture.MemberNotificationQuery{})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].Kind != "followed_work_item" || page.Items[0].RecordID != record.ID {
		t.Fatalf("retry did not commit one follower notification: %+v", page)
	}
	for range 2 {
		must(t, world.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, follower), project.ID, record.ID, "", false))
	}
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events
		WHERE (tenant_id,project_id,resource_id)=($1,$2,$3) AND event_type='work_item.unfollowed'`,
		admin.TenantID, project.ID, record.ID).Scan(&attempts))
	if attempts != 1 {
		t.Fatalf("unfollowing twice produced %d events", attempts)
	}

	private, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "private", Title: "参与者事项", RoleAssignments: map[string][]string{"reviewer": {assignee.MemberID}},
	}, "")
	must(t, err)
	must(t, world.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, assignee), project.ID, private.ID, "", true))
	revoked, err := updateAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, private.ID, workitemtx.UpdateRecordTxInput{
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
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, private.ID, workitemtx.UpdateRecordTxInput{
		Revision: revoked.Revision, AssigneeIDs: []string{}, RoleAssignments: map[string][]string{"reviewer": {assignee.MemberID}},
	})
	must(t, err)
	if count := countPrivateNotices(); count != 1 {
		t.Fatalf("combined change missed the reader added by the new role assignments: %d", count)
	}
}

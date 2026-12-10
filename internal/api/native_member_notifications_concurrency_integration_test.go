package api_test

import (
	"context"
	"net/http"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/projectfixture"
	"testing"
	"time"

	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/notificationfixture"
)

func TestMemberNotificationReadMarksRecheckRevokedReviewerAfterLockOnPostgres(t *testing.T) {
	db := openViewIntegrationDB(t, t.Context())
	repo := projectfixture.New(db)
	notifications := repo.Notifications
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reviewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	applicant := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "通知已读并发撤权")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), space.ID, reviewer.MemberID, "member")
	must(t, err)
	policy, err := repo.Definition.ReplaceSpaceAccessPolicy(ctx, definitionActorForAPITest(t, owner), space.ID, definitionfixture.ReplaceSpaceAccessPolicyInput{
		ExpectedRevision: 1, ApproverMemberIDs: []string{owner.MemberID, reviewer.MemberID},
	})
	must(t, err)
	_, err = repo.Definition.SubmitSpaceAccessRequest(ctx, definitionActorForAPITest(t, applicant), space.ID, "notification-revocation-race",
		definitionfixture.SubmitSpaceAccessRequestInput{Reason: "请开通审核空间"})
	must(t, err)
	page, err := notifications.MemberNotifications(ctx, notificationSubject(reviewer), notificationfixture.MemberNotificationQuery{})
	must(t, err)
	if len(page.Items) != 1 || page.UnreadCount != 1 {
		t.Fatalf("reviewer did not receive an unread notification: %+v", page)
	}
	notification := page.Items[0]

	revocation, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer revocation.Rollback()
	var locked string
	must(t, revocation.QueryRowContext(ctx, `SELECT id FROM tenants WHERE id=$1 FOR SHARE`, owner.TenantID).Scan(&locked))
	var blocker int32
	must(t, revocation.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM spaces
		WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, owner.TenantID, space.ID).Scan(&blocker))
	_, err = revocation.ExecContext(ctx, `UPDATE space_access_policies SET revision=revision+1
		WHERE (tenant_id,space_id)=($1,$2)`, owner.TenantID, space.ID)
	must(t, err)
	_, err = revocation.ExecContext(ctx, `DELETE FROM space_access_policy_approvers
		WHERE (tenant_id,space_id,member_id)=($1,$2,$3)`, owner.TenantID, space.ID, reviewer.MemberID)
	must(t, err)

	type result struct {
		operation string
		count     int64
		err       error
	}
	results := make(chan result, 2)
	go func() {
		_, err := notifications.MarkMemberNotificationRead(ctx, notificationSubject(reviewer), notification.ID)
		results <- result{operation: "single", err: err}
	}()
	go func() {
		count, err := notifications.MarkAllMemberNotificationsRead(ctx, notificationSubject(reviewer), "")
		results <- result{operation: "bulk", count: count, err: err}
	}()
	for {
		var waiting int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE $1::int=ANY(pg_blocking_pids(pid))`, blocker).Scan(&waiting))
		if waiting == 2 {
			break
		}
		select {
		case out := <-results:
			t.Fatalf("%s mark bypassed the held space lock: count=%d, error=%v", out.operation, out.count, out.err)
		case <-ctx.Done():
			t.Fatal("read marks never queued behind the reviewer revocation")
		case <-time.After(10 * time.Millisecond):
		}
	}
	must(t, revocation.Commit())
	for range 2 {
		select {
		case out := <-results:
			if out.operation == "single" {
				requireDomainError(t, out.err, http.StatusNotFound, "member_notification_not_found")
			} else if out.err != nil || out.count != 0 {
				t.Fatalf("bulk mark changed the revoked notification: count=%d, error=%v", out.count, out.err)
			}
		case <-ctx.Done():
			t.Fatal("read marks did not finish after reviewer revocation")
		}
	}

	_, err = repo.Definition.ReplaceSpaceAccessPolicy(ctx, definitionActorForAPITest(t, owner), space.ID, definitionfixture.ReplaceSpaceAccessPolicyInput{
		ExpectedRevision: policy.Revision + 1, ApproverMemberIDs: []string{owner.MemberID, reviewer.MemberID},
	})
	must(t, err)
	page, err = notifications.MemberNotifications(ctx, notificationSubject(reviewer), notificationfixture.MemberNotificationQuery{})
	must(t, err)
	if len(page.Items) != 1 || page.UnreadCount != 1 || page.Items[0].ID != notification.ID || page.Items[0].ReadAt != nil {
		t.Fatalf("stale read marks modified the notification: %+v", page)
	}
}

package notification

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func TestProjectAccessNotificationsOnPostgres(t *testing.T) {
	db := openNotificationTestDB(t)
	ctx := t.Context()
	const tenant, space, project = "access-inbox", "space", "project"
	const request = "01965555-0000-7000-8000-000000000001"
	execNotification(t, db, `INSERT INTO tenants (id,slug,name) VALUES ($1,$1,$1)`, tenant)
	admin := seedNotificationMember(t, db, tenant, "admin")
	reviewer := seedNotificationMember(t, db, tenant, "reviewer")
	applicant := seedNotificationMember(t, db, tenant, "applicant")
	agent, err := authz.NewMemberSubject(tenant, "agent")
	mustNotification(t, err)
	execNotification(t, db, `INSERT INTO tenant_members (tenant_id,id,kind,name) VALUES ($1,'agent','agent','agent')`, tenant)
	execNotification(t, db, `INSERT INTO spaces (tenant_id,id,name) VALUES ($1,$2,$2)`, tenant, space)
	execNotification(t, db, `INSERT INTO projects (tenant_id,id,name,space_id) VALUES ($1,$2,$2,$3)`, tenant, project, space)
	execNotification(t, db, `INSERT INTO project_members (tenant_id,project_id,member_id,role)
		VALUES ($1,$2,'admin','admin'), ($1,$2,'agent','admin')`, tenant, project)
	execNotification(t, db, `INSERT INTO space_members (tenant_id,space_id,member_id,role)
		VALUES ($1,$2,'reviewer','admin'), ($1,$2,'applicant','member')`, tenant, space)
	execNotification(t, db, `INSERT INTO member_notification_preferences (tenant_id,member_id,muted_project_ids)
		VALUES ($1,'admin',ARRAY[$2]::text[])`, tenant, project)

	service := NewService(platformdb.NewTxManager(db), ChannelConfig{}, ChannelCollaborators{Inbox: InboxCollaborators{
		Authorize: func(_ context.Context, tx *sql.Tx, subject authz.Subject, permission string) (authz.Context[sql.Tx], error) {
			return authz.NewTenantContext(tx, subject, subject.TenantID(), permission)
		},
	}})
	deliver := func(input notificationmodel.SpaceAccessNotificationWrite, commit bool) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		mustNotification(t, err)
		defer tx.Rollback()
		for range 2 {
			mustNotification(t, Writer().AppendSpaceAccess(ctx, tx, input))
		}
		if commit {
			mustNotification(t, tx.Commit())
		}
	}
	inbox := func(subject authz.Subject, kind string, want int) []notificationbiz.MemberNotification {
		t.Helper()
		page, err := service.MemberNotifications(ctx, subject, notificationbiz.MemberNotificationQuery{
			ProjectID: project, Kind: kind, UnreadOnly: true,
		})
		mustNotification(t, err)
		unread, err := service.CountUnreadMemberNotifications(ctx, subject, project, kind)
		mustNotification(t, err)
		if len(page.Items) != want || page.UnreadCount != int64(want) || unread != int64(want) {
			t.Fatalf("inbox for %s: %+v, count %d want %d", subject.MemberID(), page, unread, want)
		}
		return page.Items
	}
	review := notificationmodel.SpaceAccessNotificationWrite{
		TenantID: tenant, ProjectID: project, RequestID: request, ApplicantMemberID: applicant.MemberID(),
		Kind: notificationmodel.ProjectAccessReviewNotification, Status: "pending", OccurredAt: time.Now().UTC(),
		Recipients: []string{admin.MemberID(), reviewer.MemberID(), agent.MemberID()},
	}
	deliver(review, true)
	inbox(agent, "", 0)
	inbox(applicant, "", 0)
	direct := inbox(admin, "project_access_review", 1)[0]
	notice := inbox(reviewer, "project_access_review", 1)[0]
	for _, item := range []notificationbiz.MemberNotification{direct, notice} {
		if !item.Actionable || item.RequestID != request || item.ProjectID != project || item.SpaceID != "" ||
			item.TriggerActor == nil || item.TriggerActor.ID != applicant.MemberID() {
			t.Fatalf("incorrect pending review: %+v", item)
		}
	}
	execNotification(t, db, `UPDATE space_members SET role='member' WHERE (tenant_id,space_id,member_id)=($1,$2,'reviewer')`, tenant, space)
	inbox(reviewer, "", 0)
	if _, err := service.MarkMemberNotificationRead(ctx, reviewer, notice.ID, 1); !errs.HasCode(err, "member_notification_not_found") {
		t.Fatalf("revoked reviewer marked a notice: %v", err)
	}
	result := review
	result.Kind, result.Status, result.Recipients = notificationmodel.ProjectAccessResultNotification, "rejected", []string{applicant.MemberID()}
	deliver(result, false)
	if !inbox(admin, "", 1)[0].Actionable {
		t.Fatal("rolled-back rejection disabled the pending review")
	}
	inbox(applicant, "", 0)
	deliver(result, true)
	if resolved := inbox(admin, "", 1)[0]; resolved.Status != "rejected" || resolved.Actionable || resolved.ID != direct.ID {
		t.Fatalf("review did not reflect the rejection: %+v", resolved)
	}
	denied := inbox(applicant, "project_access_result", 1)[0]
	if denied.Status != "rejected" || denied.RequestID != request || denied.ProjectID != project || denied.Actionable ||
		denied.TriggerActor != nil || denied.SpaceID != "" || denied.Content != nil {
		t.Fatalf("incorrect result outside the project: %+v", denied)
	}
	execNotification(t, db, `DELETE FROM space_members WHERE (tenant_id,space_id,member_id)=($1,$2,'applicant')`, tenant, space)
	inbox(applicant, "", 0)
	snapshots := []notificationbiz.MemberNotificationReadSnapshot{{ID: denied.ID, MergeCount: denied.MergeCount}}
	changed, err := service.MarkMemberNotificationsRead(ctx, applicant, project, snapshots)
	mustNotification(t, err)
	if changed != 0 {
		t.Fatal("bulk mark reached a hidden result")
	}
	execNotification(t, db, `INSERT INTO project_members (tenant_id,project_id,member_id,role) VALUES ($1,$2,'applicant','viewer')`, tenant, project)
	marked, err := service.MarkMemberNotificationRead(ctx, applicant, denied.ID, denied.MergeCount)
	mustNotification(t, err)
	if marked.ReadAt == nil || marked.TriggerActor != nil || marked.Status != "rejected" {
		t.Fatalf("acknowledgement changed the result: %+v", marked)
	}
	inbox(applicant, "", 0)
}

package notification

import (
	"testing"
	"time"

	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

func TestProjectAccessNotificationClosuresOnPostgres(t *testing.T) {
	db := openNotificationTestDB(t)
	ctx := t.Context()
	const tenant, request = "inbox-closure", "01965555-0000-7000-8000-000000000002"
	execNotification(t, db, `INSERT INTO tenants (id,slug,name) VALUES ($1,$1,$1)`, tenant)
	admin := seedNotificationMember(t, db, tenant, "admin")
	applicant := seedNotificationMember(t, db, tenant, "applicant")
	execNotification(t, db, `INSERT INTO member_notification_preferences (tenant_id,member_id,muted_kinds)
		VALUES ($1,$2,ARRAY['project_access_result'])`, tenant, applicant.MemberID())
	tx, err := db.BeginTx(ctx, nil)
	mustNotification(t, err)
	defer tx.Rollback()
	write := Writer().AppendSpaceAccess
	for _, project := range []string{"withdraw", "mute", "delete", "keep"} {
		input := notificationmodel.SpaceAccessNotificationWrite{
			TenantID: tenant, ProjectID: project, RequestID: request, ApplicantMemberID: applicant.MemberID(),
			Kind: notificationmodel.ProjectAccessReviewNotification, Status: "pending",
			OccurredAt: time.Now().UTC(), Recipients: []string{admin.MemberID()},
		}
		mustNotification(t, write(ctx, tx, input))
		input.Kind = notificationmodel.ProjectAccessResultNotification
		switch project {
		case "withdraw":
			input.Status, input.Recipients = "withdrawn", nil
		case "mute":
			input.Status, input.Recipients = "approved", []string{applicant.MemberID()}
		default:
			continue
		}
		mustNotification(t, write(ctx, tx, input))
	}
	mustNotification(t, write(ctx, tx, notificationmodel.SpaceAccessNotificationWrite{
		TenantID: tenant, Kind: notificationmodel.ProjectAccessResultNotification, Status: "closed",
		ProjectIDs: []string{"delete", "mute"},
	}))
	mustNotification(t, tx.Commit())
	for project, want := range map[string]string{"withdraw": "withdrawn", "mute": "approved", "delete": "closed", "keep": "pending"} {
		var status string
		mustNotification(t, db.QueryRowContext(ctx, `SELECT status FROM member_project_access_notifications
			WHERE (tenant_id,project_id,request_id,kind)=($1,$2,$3,'project_access_review')`, tenant, project, request).Scan(&status))
		if status != want {
			t.Fatalf("review in %s has status %q, want %q", project, status, want)
		}
	}
	var headers int
	mustNotification(t, db.QueryRowContext(ctx, `SELECT count(*) FROM member_notifications WHERE tenant_id=$1`, tenant).Scan(&headers))
	if headers != 4 {
		t.Fatalf("muted or withdrawn request produced a result notice: %d headers", headers)
	}
}

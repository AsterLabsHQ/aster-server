package notification

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func TestNodeConsentRevokedPersonalNoticeOnPostgres(t *testing.T) {
	db := openNotificationTestDB(t)
	ctx := t.Context()
	const tenant, otherTenant = "consent-inbox", "other-inbox"
	execNotification(t, db, `INSERT INTO tenants (id,slug,name) VALUES ($1,$1,$1),($2,$2,$2)`, tenant, otherTenant)
	recipient := seedNotificationMember(t, db, tenant, "recipient")
	bystander := seedNotificationMember(t, db, tenant, "bystander")
	other := seedNotificationMember(t, db, otherTenant, "other")
	service := NewService(platformdb.NewTxManager(db), ChannelConfig{}, ChannelCollaborators{Inbox: InboxCollaborators{
		Authorize: func(_ context.Context, tx *sql.Tx, subject authz.Subject, permission string) (authz.Context[sql.Tx], error) {
			return authz.NewTenantContext(tx, subject, subject.TenantID(), permission)
		},
	}})

	write := func(commit bool) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		mustNotification(t, err)
		defer tx.Rollback()
		mustNotification(t, Writer().NotifyNodeConsentRevoked(ctx, tx, tenant, []string{recipient.MemberID(), recipient.MemberID(), other.MemberID()}))
		if commit {
			mustNotification(t, tx.Commit())
		}
	}
	list := func(subject authz.Subject, count int) notificationbiz.MemberNotificationPage {
		t.Helper()
		page, err := service.MemberNotifications(ctx, subject, notificationbiz.MemberNotificationQuery{Kind: notificationmodel.NodeConsentRevokedKind})
		mustNotification(t, err)
		if len(page.Items) != count || page.UnreadCount != int64(count) {
			t.Fatalf("personal inbox = %+v, want %d unread", page, count)
		}
		return page
	}
	write(false)
	list(recipient, 0)
	write(true)
	item := list(recipient, 1).Items[0]
	list(bystander, 0)
	list(other, 0)

	if item.Content == nil || item.Content.Title != nodeConsentRevokedTitle || item.Actionable || item.MergeCount != 1 {
		t.Fatalf("invalid generic notice: %+v", item)
	}
	wire, err := json.Marshal(item)
	mustNotification(t, err)
	var fields map[string]json.RawMessage
	mustNotification(t, json.Unmarshal(wire, &fields))
	if len(fields) != 7 || fields["projectId"] != nil || fields["recordId"] != nil || fields["triggerActor"] != nil {
		t.Fatalf("generic notice contains unrelated fields: %s", wire)
	}
	_, err = service.MarkMemberNotificationRead(ctx, bystander, item.ID, item.MergeCount)
	if problem, ok := errs.As(err); !ok || problem.Code != "member_notification_not_found" {
		t.Fatalf("other member could not be denied notice acknowledgement: %v", err)
	}
	ack, err := service.MarkMemberNotificationRead(ctx, recipient, item.ID, item.MergeCount)
	mustNotification(t, err)
	if ack.ReadAt == nil {
		t.Fatalf("personal notice acknowledgement did not persist: %+v", ack)
	}
	unread, err := service.CountUnreadMemberNotifications(ctx, recipient, "", notificationmodel.NodeConsentRevokedKind)
	mustNotification(t, err)
	if unread != 0 {
		t.Fatalf("personal unread count = %d after acknowledgement", unread)
	}
}

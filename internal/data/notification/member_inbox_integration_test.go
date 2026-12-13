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

func TestMemberMetricDigestWriterAndReadMarkOnPostgres(t *testing.T) {
	db := openNotificationTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	const tenant, space, project = "inbox-tenant", "space", "project"
	execNotification(t, db, `INSERT INTO tenants (id,slug,name) VALUES ($1,$1,$1)`, tenant)
	recipient := seedNotificationMember(t, db, tenant, "recipient")
	ungranted := seedNotificationMember(t, db, tenant, "ungranted")
	execNotification(t, db, `INSERT INTO spaces (tenant_id,id,name) VALUES ($1,$2,$2)`, tenant, space)
	execNotification(t, db, `INSERT INTO projects (tenant_id,id,name,space_id) VALUES ($1,$2,$2,$3)`, tenant, project, space)
	execNotification(t, db, `INSERT INTO project_members (tenant_id,project_id,member_id,role)
		VALUES ($1,$2,$3,'viewer')`, tenant, project, recipient.MemberID())
	seedNotificationChannelRun(t, db, tenant, project, recipient.MemberID())
	service := NewService(platformdb.NewTxManager(db), ChannelConfig{}, ChannelCollaborators{Inbox: InboxCollaborators{
		Authorize: func(_ context.Context, tx *sql.Tx, subject authz.Subject, permission string) (authz.Context[sql.Tx], error) {
			return authz.NewTenantContext(tx, subject, subject.TenantID(), permission)
		},
		RenderMetricDigest: func(_ context.Context, _ *sql.Tx, subject authz.Subject, title string, _ []byte, at time.Time, _ string) (notificationbiz.NotificationContent, error) {
			if subject != recipient || at.IsZero() {
				t.Fatalf("digest was rendered with the wrong receipt or schedule: %v %v", subject, at)
			}
			return notificationbiz.NotificationContent{Title: title, MetricDigest: &MetricDigestContent{ScheduledFor: at}}, nil
		},
	}})

	write := func(commit bool) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		mustNotification(t, err)
		defer tx.Rollback()
		input := notificationmodel.MetricDigestInboxWrite{
			TenantID: tenant, ProjectID: project, RunID: "run", Recipients: []string{recipient.MemberID(), ungranted.MemberID()},
		}
		count, err := EnqueueMemberMetricDigestTx(ctx, tx, input)
		mustNotification(t, err)
		if count != 1 {
			t.Fatalf("inbox writer produced %d receipts for one eligible recipient", count)
		}
		if !commit {
			mustNotification(t, tx.Rollback())
			return
		}
		count, err = EnqueueMemberMetricDigestTx(ctx, tx, input)
		mustNotification(t, err)
		if count != 0 {
			t.Fatalf("inbox writer duplicated the same scheduled run: %d", count)
		}
		mustNotification(t, tx.Commit())
	}
	wantUnread := func(subject authz.Subject, want int64) {
		t.Helper()
		got, err := service.CountUnreadMemberNotifications(ctx, subject, project, "metric_digest")
		mustNotification(t, err)
		if got != want {
			t.Fatalf("unread digest count = %d, want %d", got, want)
		}
	}

	write(false)
	wantUnread(recipient, 0)
	write(true)
	wantUnread(recipient, 1)
	wantUnread(ungranted, 0)
	page, err := service.MemberNotifications(ctx, recipient, notificationbiz.MemberNotificationQuery{ProjectID: project, UnreadOnly: true})
	mustNotification(t, err)
	if len(page.Items) != 1 || page.UnreadCount != 1 || page.Items[0].Kind != "metric_digest" {
		t.Fatalf("inbox did not project the committed digest: %+v", page)
	}
	id := page.Items[0].ID
	snapshot := notificationbiz.MemberNotificationReadSnapshot{ID: id, MergeCount: page.Items[0].MergeCount}
	tooMany := make([]notificationbiz.MemberNotificationReadSnapshot, maxNotificationReadSnapshots+1)
	for _, items := range [][]notificationbiz.MemberNotificationReadSnapshot{
		nil, {snapshot, snapshot}, {{ID: id}}, tooMany,
	} {
		_, err := service.MarkMemberNotificationsRead(ctx, recipient, project, items)
		if problem, ok := errs.As(err); !ok || problem.Code != "invalid_notification_read_snapshot" {
			t.Fatalf("invalid client snapshot was accepted: %v", err)
		}
	}
	digest, err := service.MemberMetricDigest(ctx, recipient, id)
	mustNotification(t, err)
	if digest.Title != "Scheduled updates" || digest.MetricDigest == nil || digest.MetricDigest.ScheduledFor.IsZero() {
		t.Fatalf("unexpected member digest: %+v", digest)
	}

	barrier, err := db.BeginTx(ctx, nil)
	mustNotification(t, err)
	defer barrier.Rollback()
	mustNotification(t, LockMemberNotificationRecipientsTx(ctx, barrier, tenant, []string{project}, []string{recipient.MemberID()}))
	var blocker int
	mustNotification(t, barrier.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&blocker))
	type markResult struct {
		notice notificationbiz.MemberNotification
		err    error
	}
	finished := make(chan markResult, 1)
	go func() {
		notice, err := service.MarkMemberNotificationRead(ctx, recipient, id, page.Items[0].MergeCount)
		finished <- markResult{notice, err}
	}()
	requireNotificationAdvisoryWait(t, ctx, db, blocker)
	mustNotification(t, barrier.Commit())
	marked := <-finished
	mustNotification(t, marked.err)
	if marked.notice.ID != id || marked.notice.ReadAt == nil {
		t.Fatalf("mark did not settle the locked receipt: %+v", marked.notice)
	}
	wantUnread(recipient, 0)
	replayed, err := service.MarkMemberNotificationRead(ctx, recipient, id, page.Items[0].MergeCount)
	mustNotification(t, err)
	if replayed.ReadAt == nil || !replayed.ReadAt.Equal(*marked.notice.ReadAt) {
		t.Fatalf("read retry changed the persistent read time: %+v, first %v", replayed, marked.notice.ReadAt)
	}

	execNotification(t, db, `DELETE FROM project_members WHERE (tenant_id,project_id,member_id)=($1,$2,$3)`, tenant, project, recipient.MemberID())
	_, err = service.MemberMetricDigest(ctx, recipient, id)
	if domainErr, ok := errs.As(err); !ok || domainErr.Code != "member_notification_not_found" {
		t.Fatalf("revoked recipient could open the digest: %v", err)
	}
}

func requireNotificationAdvisoryWait(t *testing.T, ctx context.Context, db *sql.DB, blocker int) {
	t.Helper()
	timeout, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		mustNotification(t, db.QueryRowContext(timeout, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE wait_event='advisory' AND $1::integer=ANY(pg_blocking_pids(pid)))`, blocker).Scan(&waiting))
		if waiting {
			return
		}
		select {
		case <-timeout.Done():
			t.Fatal("read mark did not wait for the advisory recipient lock")
		case <-ticker.C:
		}
	}
}

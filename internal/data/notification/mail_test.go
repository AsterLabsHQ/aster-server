package notification

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/clock"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
	"github.com/AsterLabsHQ/aster-server/pkg/smtpmail"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

type sentNotificationMail struct {
	to      string
	subject string
	body    string
}

type captureNotificationMailSender struct {
	mu      sync.Mutex
	sent    []sentNotificationMail
	sendErr error
	hook    func(ctx context.Context, to, subject, body string) error
}

func (c *captureNotificationMailSender) SendPlainText(ctx context.Context, to, subject, body string) error {
	if c.hook != nil {
		if err := c.hook(ctx, to, subject, body); err != nil {
			return err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sendErr != nil {
		return c.sendErr
	}
	c.sent = append(c.sent, sentNotificationMail{to: to, subject: subject, body: body})
	return nil
}

func (c *captureNotificationMailSender) drain() []sentNotificationMail {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := append([]sentNotificationMail(nil), c.sent...)
	c.sent = nil
	return out
}

type loopbackSMTPFixture struct {
	addr         string
	close        func()
	mu           sync.Mutex
	envelopeFrom string
	envelopeTo   string
	data         string
}

func startLoopbackSMTPFixture(t *testing.T, rcptReject string) *loopbackSMTPFixture {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &loopbackSMTPFixture{addr: ln.Addr().String()}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		writer := bufio.NewWriter(conn)
		writeLine := func(line string) bool {
			if _, err := writer.WriteString(line + "\r\n"); err != nil {
				return false
			}
			return writer.Flush() == nil
		}
		if !writeLine("220 localhost ESMTP") {
			return
		}
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			cmd := strings.TrimRight(line, "\r\n")
			upper := strings.ToUpper(cmd)
			switch {
			case strings.HasPrefix(upper, "EHLO "):
				if !writeLine("250 localhost") {
					return
				}
			case strings.HasPrefix(upper, "MAIL FROM:"):
				srv.mu.Lock()
				srv.envelopeFrom = strings.TrimSpace(cmd[len("MAIL FROM:"):])
				srv.mu.Unlock()
				if !writeLine("250 OK") {
					return
				}
			case strings.HasPrefix(upper, "RCPT TO:"):
				srv.mu.Lock()
				srv.envelopeTo = strings.TrimSpace(cmd[len("RCPT TO:"):])
				srv.mu.Unlock()
				if rcptReject != "" {
					writeLine(rcptReject)
					return
				}
				if !writeLine("250 OK") {
					return
				}
			case upper == "DATA":
				if !writeLine("354 End data with <CR><LF>.<CR><LF>") {
					return
				}
				var body strings.Builder
				for {
					dataLine, err := reader.ReadString('\n')
					if err != nil {
						return
					}
					trimmed := strings.TrimRight(dataLine, "\r\n")
					if trimmed == "." {
						break
					}
					trimmed = strings.TrimPrefix(trimmed, "..")
					body.WriteString(trimmed)
					body.WriteString("\r\n")
				}
				srv.mu.Lock()
				srv.data = body.String()
				srv.mu.Unlock()
				if !writeLine("250 Queued") {
					return
				}
			case upper == "QUIT":
				writeLine("221 Bye")
				return
			default:
				writeLine("502 Unsupported")
				return
			}
		}
	}()
	srv.close = func() {
		_ = ln.Close()
		wg.Wait()
	}
	t.Cleanup(srv.close)
	return srv
}

type logCaptureHandler struct {
	mu      sync.Mutex
	records []string
}

func (h *logCaptureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *logCaptureHandler) Handle(_ context.Context, r slog.Record) error {
	var b strings.Builder
	b.WriteString(r.Message)
	r.Attrs(func(a slog.Attr) bool {
		b.WriteByte(' ')
		b.WriteString(a.Key)
		b.WriteByte('=')
		b.WriteString(a.Value.String())
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, b.String())
	h.mu.Unlock()
	return nil
}

func (h *logCaptureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *logCaptureHandler) WithGroup(string) slog.Handler      { return h }

func (h *logCaptureHandler) text() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.records, "\n")
}

func TestProjectAccessNotificationMail(t *testing.T) {
	for _, tc := range []struct {
		kind, status, title string
	}{
		{"project_access_review", "pending", "申请人 申请访问项目"},
		{"project_access_review", "withdrawn", "项目访问申请状态已更新"},
		{"project_access_result", "approved", "你的项目访问申请已通过"},
		{"project_access_result", "rejected", "你的项目访问申请未通过"},
		{"project_access_result", "closed", "你的项目访问申请已关闭"},
	} {
		item := notificationbiz.MemberNotification{
			Kind: tc.kind, Status: tc.status, Actionable: tc.status == "pending",
			TriggerActor: &notificationmodel.MemberNotificationActor{Name: "申请人"},
		}
		if got := notificationMailTitle(item); got != tc.title {
			t.Errorf("%s %s: title %q, want %q", tc.kind, tc.status, got, tc.title)
		}
	}
}

func TestNotificationMailHeaderInjectionAndDSTSchedule(t *testing.T) {
	item := notificationbiz.MemberNotification{
		ID:        "019b76da-a800-7000-8000-000000000001",
		Kind:      notificationmodel.WorkItemAssignedKind,
		ProjectID: "proj-1",
		RecordID:  "019b76da-a800-7e34-a779-9aa59db4f3b1",
		Content: &notificationbiz.NotificationContent{
			Title: "你被指派负责「紧急缺陷\r\nBcc: evil@example.test\nX-Injected: yes」",
			Link: &NotificationLink{
				ProjectID:  "proj-1",
				WorkItemID: "019b76da-a800-7e34-a779-9aa59db4f3b1",
			},
		},
	}
	subject, body := formatInstantNotificationMail(
		"星尘\r\nCc: attacker@example.test",
		item,
		"https://demo.ones.example.test/projects/{projectId}/records/{workItemId}",
		"https://demo.ones.example.test",
	)
	if smtpmail.HasHeaderControl(subject) {
		t.Fatalf("subject kept control characters: %q", subject)
	}
	if !strings.Contains(body, "https://demo.ones.example.test/projects/proj-1/records/019b76da-a800-7e34-a779-9aa59db4f3b1") ||
		!strings.Contains(body, "通知偏好设置") {
		t.Fatalf("body missing link or opt-out line: %q", body)
	}

	srv := startLoopbackSMTPFixture(t, "")
	client, err := smtpmail.NewClient(smtpmail.Config{
		SMTPAddr: srv.addr,
		From:     "Aster <no-reply@example.test>",
	})
	mustNotification(t, err)
	mustNotification(t, client.SendPlainText(t.Context(), "member@example.test", subject, body))
	srv.close()
	head, _, ok := strings.Cut(srv.data, "\r\n\r\n")
	if !ok {
		t.Fatalf("missing header separator in %q", srv.data)
	}
	if strings.Contains(head, "Bcc:") || strings.Contains(head, "Cc:") || strings.Contains(head, "X-Injected:") {
		t.Fatalf("header injection occurred: %q", head)
	}

	// DST spring-forward in America/New_York: 2026-03-08 jumps 02:00 EST -> 03:00 EDT.
	// 2026-03-07 09:00 EST = 14:00 UTC -> next run 2026-03-08 09:00 EDT = 13:00 UTC (23h later).
	beforeSpring := time.Date(2026, 3, 7, 14, 0, 0, 0, time.UTC)
	springNext, err := nextDailyRunAt(beforeSpring, "America/New_York", 9)
	mustNotification(t, err)
	wantSpring := time.Date(2026, 3, 8, 13, 0, 0, 0, time.UTC)
	if !springNext.Equal(wantSpring) {
		t.Fatalf("spring-forward next = %v, want %v", springNext, wantSpring)
	}

	// Non-existent hour 02:00 on America/New_York spring-forward fires at the jump
	// instant 03:00 EDT (07:00 UTC), never backwards at 01:00 EST (06:00 UTC).
	beforeMissingNY := time.Date(2026, 3, 7, 7, 0, 0, 0, time.UTC) // 02:00 EST
	missingNY, err := nextDailyRunAt(beforeMissingNY, "America/New_York", 2)
	mustNotification(t, err)
	wantMissingNY := time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC) // 03:00 EDT
	if !missingNY.Equal(wantMissingNY) {
		t.Fatalf("spring-forward missing hour NY = %v, want %v", missingNY, wantMissingNY)
	}
	afterMissingNY, err := nextDailyRunAt(wantMissingNY, "America/New_York", 2)
	mustNotification(t, err)
	wantNextDayNY := time.Date(2026, 3, 9, 6, 0, 0, 0, time.UTC) // 02:00 EDT
	if !afterMissingNY.Equal(wantNextDayNY) {
		t.Fatalf("day after missing hour NY = %v, want %v", afterMissingNY, wantNextDayNY)
	}

	// Non-existent hour 02:00 on Europe/Berlin spring-forward (2026-03-29 02:00 CET -> 03:00 CEST = 01:00 UTC).
	beforeMissingBerlin := time.Date(2026, 3, 28, 1, 0, 0, 0, time.UTC) // 02:00 CET
	missingBerlin, err := nextDailyRunAt(beforeMissingBerlin, "Europe/Berlin", 2)
	mustNotification(t, err)
	wantMissingBerlin := time.Date(2026, 3, 29, 1, 0, 0, 0, time.UTC) // 03:00 CEST
	if !missingBerlin.Equal(wantMissingBerlin) {
		t.Fatalf("spring-forward missing hour Berlin = %v, want %v", missingBerlin, wantMissingBerlin)
	}

	// DST fall-back in America/New_York: 2026-11-01 repeats 01:00.
	// 2026-10-31 09:00 EDT = 13:00 UTC -> next run 2026-11-01 09:00 EST = 14:00 UTC (25h later).
	beforeFall := time.Date(2026, 10, 31, 13, 0, 0, 0, time.UTC)
	fallNext, err := nextDailyRunAt(beforeFall, "America/New_York", 9)
	mustNotification(t, err)
	wantFall := time.Date(2026, 11, 1, 14, 0, 0, 0, time.UTC)
	if !fallNext.Equal(wantFall) {
		t.Fatalf("fall-back next = %v, want %v", fallNext, wantFall)
	}

	// Repeated hour 01:00 on fall-back day must advance to next day, never twice on Nov 1.
	firstOneAM := time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC) // 01:00 EDT
	afterOneAM, err := nextDailyRunAt(firstOneAM, "America/New_York", 1)
	mustNotification(t, err)
	wantNextDayOneAM := time.Date(2026, 11, 2, 6, 0, 0, 0, time.UTC) // 01:00 EST next day
	if !afterOneAM.Equal(wantNextDayOneAM) {
		t.Fatalf("fall-back repeated hour NY = %v, want %v", afterOneAM, wantNextDayOneAM)
	}

	// Repeated hour 02:00 on Europe/Berlin fall-back (2026-10-25): fires at first
	// 02:00 CEST (00:00 UTC), then advances to next day 02:00 CET (01:00 UTC).
	beforeFallBerlin := time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC) // 02:00 CEST
	firstFallBerlin, err := nextDailyRunAt(beforeFallBerlin, "Europe/Berlin", 2)
	mustNotification(t, err)
	wantFirstFallBerlin := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC) // first 02:00 CEST
	if !firstFallBerlin.Equal(wantFirstFallBerlin) {
		t.Fatalf("fall-back first repeated hour Berlin = %v, want %v", firstFallBerlin, wantFirstFallBerlin)
	}
	afterFallBerlin, err := nextDailyRunAt(wantFirstFallBerlin, "Europe/Berlin", 2)
	mustNotification(t, err)
	wantNextDayBerlin := time.Date(2026, 10, 26, 1, 0, 0, 0, time.UTC) // 02:00 CET
	if !afterFallBerlin.Equal(wantNextDayBerlin) {
		t.Fatalf("fall-back next day Berlin = %v, want %v", afterFallBerlin, wantNextDayBerlin)
	}
}

func newMailTestService(t *testing.T, db *sql.DB, authorize func(context.Context, *sql.Tx, authz.Subject, string) (authz.Context[sql.Tx], error)) *Service {
	t.Helper()
	channels, err := NewChannelConfig(nil, "https://links.example.test/projects/{projectId}/records/{workItemId}")
	mustNotification(t, err)
	channels = channels.WithOrganizationOrigin(func(_ context.Context, tx *sql.Tx, tenantID string) (string, error) {
		var slug string
		if err := tx.QueryRowContext(t.Context(), `SELECT slug FROM tenants WHERE id = $1`, tenantID).Scan(&slug); err != nil {
			return "", err
		}
		return "https://" + slug + ".ones.example.test", nil
	})
	if authorize == nil {
		authorize = func(_ context.Context, tx *sql.Tx, subject authz.Subject, permission string) (authz.Context[sql.Tx], error) {
			return authz.NewTenantContext(tx, subject, subject.TenantID(), permission)
		}
	}
	return NewService(platformdb.NewTxManager(db), channels, ChannelCollaborators{
		Inbox: InboxCollaborators{Authorize: authorize},
	})
}

func attachVerifiedEmail(t *testing.T, db *sql.DB, tenantID, memberID, email string) {
	t.Helper()
	// Only a personal account has contacts, and the demo accounts belong to the organization.
	execNotification(t, db, `DELETE FROM managed_logins WHERE tenant_id = $1
		AND user_id = (SELECT user_id FROM tenant_members WHERE (tenant_id, id) = ($1, $2))`, tenantID, memberID)
	execNotification(t, db, `ALTER TABLE users DISABLE TRIGGER account_owner_immutable`)
	execNotification(t, db, `UPDATE users SET managed_by_tenant_id = NULL
		WHERE id = (SELECT user_id FROM tenant_members WHERE (tenant_id, id) = ($1, $2))`, tenantID, memberID)
	execNotification(t, db, `ALTER TABLE users ENABLE TRIGGER account_owner_immutable`)
	execNotification(t, db, `INSERT INTO account_contacts (user_id, kind, normalized_value, verified_at)
		SELECT user_id, 'email', $3, statement_timestamp()
		FROM tenant_members WHERE (tenant_id, id) = ($1, $2)`, tenantID, memberID, email)
}

func seedPersonalAssignedNotice(t *testing.T, db *sql.DB, tenantID, projectID, recordID, memberID string, at time.Time) string {
	t.Helper()
	id, err := platformid.NewString()
	mustNotification(t, err)
	eventID, err := platformid.NewString()
	mustNotification(t, err)
	execNotification(t, db, `INSERT INTO member_notifications
		(tenant_id, id, recipient_member_id, kind, created_at, latest_at, latest_source_id, merge_count)
		VALUES ($1, $2, $3, 'work_item_assigned', $4, $4, $5, 1)`,
		tenantID, id, memberID, at, eventID)
	execNotification(t, db, `INSERT INTO member_personal_notifications
		(tenant_id, notification_id, recipient_member_id, kind, project_id, record_id, source_id, event_id, event_type)
		VALUES ($1, $2, $3, 'work_item_assigned', $4, $5::uuid, $6, $6, 'work_item.assignees_changed')`,
		tenantID, id, memberID, projectID, recordID, eventID)
	return id
}

func seedDeletedFollowedNotice(t *testing.T, db *sql.DB, tenantID, projectID, recordID, memberID string, at time.Time) string {
	t.Helper()
	id, err := platformid.NewString()
	mustNotification(t, err)
	eventID, err := platformid.NewString()
	mustNotification(t, err)
	execNotification(t, db, `INSERT INTO member_notifications
		(tenant_id, id, recipient_member_id, kind, created_at, latest_at, latest_source_id, merge_count)
		VALUES ($1, $2, $3, 'followed_work_item', $4, $4, $5, 1)`,
		tenantID, id, memberID, at, eventID)
	execNotification(t, db, `INSERT INTO audit_events (tenant_id, project_id, id, request_id, event_type, resource_type, resource_id, actor_member_id, details, occurred_at)
		VALUES ($1, $2, $3, 'req-deleted', 'work_item.deleted', 'work_item', $4, 'fang', '{}', $5)`, tenantID, projectID, eventID, recordID, at)
	execNotification(t, db, `INSERT INTO member_follower_notifications
		(tenant_id, notification_id, recipient_member_id, kind, project_id, record_id, event_id, event_type)
		VALUES ($1, $2, $3, 'followed_work_item', $4, $5::uuid, $6, 'work_item.deleted')`,
		tenantID, id, memberID, projectID, recordID, eventID)
	return id
}

func TestNotificationMailExpiredLeaseOnPostgres(t *testing.T) {
	db := openNotificationTestDB(t)
	ctx := t.Context()
	mustNotification(t, platformschema.SeedDemo(ctx, db))
	const tenant, project, record = platformschema.DemoTenantID, platformschema.DemoProjectID, "019b76da-a800-7e34-a779-9aa59db4f3b1"
	service := newMailTestService(t, db, nil)
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	latest := now.Add(-5 * time.Minute)
	execNotification(t, db, `INSERT INTO member_notification_preferences (tenant_id, member_id, email_mode)
		VALUES ($1, 'zhou', 'instant')`, tenant)
	id := seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", latest)
	instant, err := service.claimNextNotificationMail(ctx, now)
	mustNotification(t, err)
	execNotification(t, db, `INSERT INTO member_notification_preferences (tenant_id, member_id, email_mode, email_daily_next_at)
		VALUES ($1, 'chen', 'daily', $2)`, tenant, now)
	daily, err := service.claimNextNotificationMail(ctx, now)
	mustNotification(t, err)
	if instant.notificationID != id || !daily.daily || daily.memberID != "chen" {
		t.Fatal("expected an instant notice for zhou and a daily digest for chen")
	}

	// Keep both tokens so the expiry check alone must prevent settlement.
	execNotification(t, db, `UPDATE member_notification_mail_deliveries SET lease_expires_at=clock_timestamp()-interval '1 second'
		WHERE (tenant_id, notification_id)=($1, $2)`, tenant, id)
	execNotification(t, db, `UPDATE member_notification_preferences SET email_daily_lease_expires_at=clock_timestamp()-interval '1 second'
		WHERE (tenant_id, member_id)=($1, 'chen')`, tenant)
	for _, outcome := range []notificationMailOutcome{
		{kind: "sent", latestAt: latest, memberDay: "2026-06-01"},
		{kind: "failed", latestAt: latest},
		{kind: "skipped", reason: "not_visible", advance: true},
	} {
		mustNotification(t, service.settleNotificationMail(ctx, instant, now, outcome))
		mustNotification(t, service.settleNotificationMail(ctx, daily, now, outcome))
	}
	var unchanged bool
	mustNotification(t, db.QueryRowContext(ctx, `SELECT d.status='leased' AND d.lease_token=$3::uuid
		AND d.next_attempt_at IS NULL AND d.sent_at IS NULL AND p.email_sent_count=0
		FROM member_notification_mail_deliveries d JOIN member_notification_preferences p
			ON (p.tenant_id, p.member_id)=(d.tenant_id, d.recipient_member_id)
		WHERE (d.tenant_id, d.notification_id)=($1, $2)`, tenant, id, instant.token).Scan(&unchanged))
	if !unchanged {
		t.Fatal("expired instant delivery settled")
	}
	mustNotification(t, db.QueryRowContext(ctx, `SELECT email_daily_lease_token=$2::uuid AND email_daily_next_at=$3
		AND email_since_at IS NULL AND email_sent_count=0 AND email_daily_attempts=1
		FROM member_notification_preferences WHERE (tenant_id, member_id)=($1, 'chen')`, tenant, daily.token, now).Scan(&unchanged))
	if !unchanged {
		t.Fatal("expired daily digest settled")
	}
}

func TestNotificationMailInstantLifecycleOnPostgres(t *testing.T) {
	db := openNotificationTestDB(t)
	ctx := t.Context()
	mustNotification(t, platformschema.SeedDemo(ctx, db))
	const tenant, project, record = platformschema.DemoTenantID, platformschema.DemoProjectID, "019b76da-a800-7e34-a779-9aa59db4f3b1"
	zhou, err := authz.NewMemberSubject(tenant, "zhou")
	mustNotification(t, err)
	attachVerifiedEmail(t, db, tenant, "zhou", "zhou@example.test")

	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	fixedClock := clock.NewFixed(base.Add(-time.Minute))
	service := newMailTestService(t, db, nil)
	service.clock = fixedClock

	// Pre-existing unread notice created before switching instant on must NOT be mailed.
	nBefore := seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", base.Add(-5*time.Minute))
	_, err = service.UpdateMemberNotificationPreferences(ctx, zhou, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 0,
		MutedKinds:       []string{},
		MutedProjectIDs:  []string{},
		Email:            &notificationbiz.EmailNotificationPreferencesInput{Mode: notificationmodel.EmailModeInstant},
	})
	mustNotification(t, err)

	// Seed notices after switch, then change another setting (must not move cutoff).
	n1 := seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", base)
	nRead := seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", base)
	seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", base.Add(-25*time.Hour))

	fixedClock.Set(base.Add(time.Minute))
	_, err = service.UpdateMemberNotificationPreferences(ctx, zhou, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 1,
		MutedKinds:       []string{"work_item_due"},
		MutedProjectIDs:  []string{},
		Email:            &notificationbiz.EmailNotificationPreferencesInput{Mode: notificationmodel.EmailModeInstant},
	})
	mustNotification(t, err)

	sender := &captureNotificationMailSender{}
	// Before 2 minutes: nothing is sent (nBefore is older than the instant switch cutoff).
	worked, err := service.DeliverNextNotificationMailAt(ctx, sender, base.Add(119*time.Second))
	mustNotification(t, err)
	if worked || len(sender.drain()) != 0 {
		t.Fatal("sent instant mail before 2-minute delay or for pre-switch notice")
	}

	// Read one notice before 2 minutes: it must never be mailed.
	execNotification(t, db, `UPDATE member_notifications SET read_at = $3 WHERE (tenant_id, id) = ($1, $2)`,
		tenant, nRead, base.Add(90*time.Second))

	// At exactly 2 minutes: n1 is sent (pre-switch, old, and read notices are ignored).
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, base.Add(2*time.Minute))
	mustNotification(t, err)
	if !worked {
		t.Fatal("expected instant mail at 2 minutes")
	}
	mails := sender.drain()
	if len(mails) != 1 || mails[0].to != "zhou@example.test" ||
		!strings.Contains(mails[0].body, "山路相遇") ||
		!strings.Contains(mails[0].body, "https://demo.ones.example.test/projects/"+project+"/records/"+record) ||
		!strings.Contains(mails[0].body, "通知偏好设置") {
		t.Fatalf("unexpected instant mail: %+v", mails)
	}
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, base.Add(2*time.Minute))
	mustNotification(t, err)
	if worked {
		t.Fatal("sent pre-switch, old, or read notice")
	}

	// Merging nBefore after the switch moves its latest_at past the cutoff so it goes out.
	execNotification(t, db, `UPDATE member_notifications SET latest_at = $3, merge_count = 2 WHERE (tenant_id, id) = ($1, $2)`,
		tenant, nBefore, base.Add(3*time.Minute))
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, base.Add(5*time.Minute))
	mustNotification(t, err)
	if !worked || len(sender.drain()) != 1 {
		t.Fatal("did not send pre-switch notice after new merge moved latest_at past cutoff")
	}

	// Merge moves latest_at forward on n1: must wait 10 minutes after last mail (sent at base+2m -> due at base+12m).
	execNotification(t, db, `UPDATE member_notifications SET latest_at = $3, merge_count = 2 WHERE (tenant_id, id) = ($1, $2)`,
		tenant, n1, base.Add(5*time.Minute))
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, base.Add(11*time.Minute+59*time.Second))
	mustNotification(t, err)
	if worked || len(sender.drain()) != 0 {
		t.Fatal("re-sent merged notice before 10-minute cooldown")
	}
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, base.Add(12*time.Minute))
	mustNotification(t, err)
	if !worked || len(sender.drain()) != 1 {
		t.Fatal("did not re-send merged notice after 10-minute cooldown")
	}

	// Without further news, it is never sent again.
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, base.Add(30*time.Minute))
	mustNotification(t, err)
	if worked || len(sender.drain()) != 0 {
		t.Fatal("re-sent notice without new merge")
	}
}

func TestNotificationMailDailyTimeZonesDSTAndOverflowOnPostgres(t *testing.T) {
	db := openNotificationTestDB(t)
	ctx := t.Context()
	mustNotification(t, platformschema.SeedDemo(ctx, db))
	const tenant, project, record = platformschema.DemoTenantID, platformschema.DemoProjectID, "019b76da-a800-7e34-a779-9aa59db4f3b1"
	zhou, err := authz.NewMemberSubject(tenant, "zhou")
	mustNotification(t, err)
	chen, err := authz.NewMemberSubject(tenant, "chen")
	mustNotification(t, err)
	attachVerifiedEmail(t, db, tenant, "zhou", "zhou@example.test")
	attachVerifiedEmail(t, db, tenant, "chen", "chen@example.test")

	// Before DST spring-forward (2026-03-07):
	// Asia/Shanghai 09:00 = 01:00 UTC; America/New_York 09:00 EST = 14:00 UTC.
	shDay1 := time.Date(2026, 3, 7, 1, 0, 0, 0, time.UTC)
	nyDay1 := time.Date(2026, 3, 7, 14, 0, 0, 0, time.UTC)
	fixedClock := clock.NewFixed(shDay1.Add(-2 * time.Hour))
	service := newMailTestService(t, db, nil)
	service.clock = fixedClock

	// Pre-switch unread notice for zhou must NOT appear in the first daily digest.
	seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", shDay1.Add(-3*time.Hour))

	shanghai, ny := "Asia/Shanghai", "America/New_York"
	hour9 := 9
	_, err = service.UpdateMemberNotificationPreferences(ctx, zhou, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 0, MutedKinds: []string{}, MutedProjectIDs: []string{},
		Email: &notificationbiz.EmailNotificationPreferencesInput{Mode: "daily", TimeZone: &shanghai, DailyHour: &hour9},
	})
	mustNotification(t, err)
	_, err = service.UpdateMemberNotificationPreferences(ctx, chen, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 0, MutedKinds: []string{}, MutedProjectIDs: []string{},
		Email: &notificationbiz.EmailNotificationPreferencesInput{Mode: "daily", TimeZone: &ny, DailyHour: &hour9},
	})
	mustNotification(t, err)

	// Seed 55 unread notices for zhou after the switch (tests >50 truncation and exclusion of pre-switch notice)
	// and 0 for chen on day 1 (tests no empty mail).
	for i := range 55 {
		seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", shDay1.Add(-time.Duration(60-i)*time.Minute))
	}

	sender := &captureNotificationMailSender{}
	// At 01:00 UTC (09:00 Asia/Shanghai), only zhou runs and gets exactly 55 (not 56).
	worked, err := service.DeliverNextNotificationMailAt(ctx, sender, shDay1)
	mustNotification(t, err)
	if !worked {
		t.Fatal("expected Asia/Shanghai daily digest")
	}
	mails := sender.drain()
	if len(mails) != 1 || mails[0].to != "zhou@example.test" ||
		!strings.Contains(mails[0].subject, "55") ||
		!strings.Contains(mails[0].body, "50. ") ||
		strings.Contains(mails[0].body, "51. ") ||
		!strings.Contains(mails[0].body, "还有 5 条未读通知") {
		t.Fatalf("unexpected 55-notice daily digest: %+v", mails)
	}
	// Nothing else due at 01:00 UTC (New York is still 20:00 previous day).
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, shDay1)
	mustNotification(t, err)
	if worked || len(sender.drain()) != 0 {
		t.Fatal("unexpected extra mail at Asia/Shanghai hour")
	}

	// At 14:00 UTC (09:00 EST New York), chen has 0 notices -> no mail sent, schedule advances over DST to 2026-03-08 09:00 EDT (13:00 UTC).
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, nyDay1)
	mustNotification(t, err)
	if !worked || len(sender.drain()) != 0 {
		t.Fatal("sent empty daily mail when there were no notices")
	}
	var nextNY time.Time
	mustNotification(t, db.QueryRowContext(ctx, `SELECT email_daily_next_at FROM member_notification_preferences WHERE (tenant_id, member_id) = ($1, 'chen')`, tenant).Scan(&nextNY))
	wantDST := time.Date(2026, 3, 8, 13, 0, 0, 0, time.UTC)
	if !nextNY.UTC().Equal(wantDST) {
		t.Fatalf("DST daily next = %v, want %v (09:00 EDT)", nextNY.UTC(), wantDST)
	}

	// Next day for zhou with no new notices sends nothing (previous 55 are already behind cursor).
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, shDay1.Add(24*time.Hour))
	mustNotification(t, err)
	if !worked || len(sender.drain()) != 0 {
		t.Fatal("daily mail re-sent old unread notices with no news")
	}

	// Seed 1 notice for chen and verify delivery at 13:00 UTC (09:00 EDT, 23h after EST run), not before.
	seedPersonalAssignedNotice(t, db, tenant, project, record, "chen", wantDST.Add(-time.Hour))
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, wantDST.Add(-time.Minute))
	mustNotification(t, err)
	if worked || len(sender.drain()) != 0 {
		t.Fatal("daily mail fired before 09:00 EDT after DST switch")
	}
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, wantDST)
	mustNotification(t, err)
	if !worked {
		t.Fatal("daily mail did not fire at 09:00 EDT after DST switch")
	}
	mails = sender.drain()
	if len(mails) != 1 || mails[0].to != "chen@example.test" {
		t.Fatalf("unexpected DST daily mail: %+v", mails)
	}
}

func TestCommentReplyMailRechecksProjectAccess(t *testing.T) {
	db := openNotificationTestDB(t)
	ctx := t.Context()
	mustNotification(t, platformschema.SeedDemo(ctx, db))
	const tenant, project, record = platformschema.DemoTenantID, platformschema.DemoProjectID, "019b76da-a800-7e34-a779-9aa59db4f3b1"
	now := time.Date(2026, 6, 2, 12, 0, 0, 0, time.UTC)
	service := newMailTestService(t, db, nil)
	service.clock = clock.NewFixed(now.Add(-10 * time.Minute))
	for _, id := range []string{"zhou", "lin"} {
		attachVerifiedEmail(t, db, tenant, id, id+"@example.test")
		member, err := authz.NewMemberSubject(tenant, id)
		mustNotification(t, err)
		_, err = service.UpdateMemberNotificationPreferences(ctx, member, notificationbiz.UpdateMemberNotificationPreferencesInput{
			MutedKinds: []string{}, MutedProjectIDs: []string{project},
			Email: &notificationbiz.EmailNotificationPreferencesInput{Mode: "instant", Kinds: []string{"comment_reply"}},
		})
		mustNotification(t, err)
	}
	comment := func(author, parent string) string {
		t.Helper()
		id, err := platformid.NewString()
		mustNotification(t, err)
		execNotification(t, db, `INSERT INTO record_comments
			(tenant_id,project_id,record_id,author_member_id,body,parent_comment_id,id)
			VALUES ($1,$2,$3,$4,'仅限站内查看',NULLIF($5::text,'')::uuid,$6)`,
			tenant, project, record, author, parent, id)
		return id
	}
	root := comment("lin", "")
	comment("zhou", root)
	reply := comment("producer", root)
	eventID, err := platformid.NewString()
	mustNotification(t, err)
	at := now.Add(-5 * time.Minute)
	execNotification(t, db, `INSERT INTO audit_events (tenant_id,project_id,id,request_id,event_type,resource_type,resource_id,actor_member_id,details,occurred_at)
		VALUES ($1,$2,$3,'req-reply','work_item.comment_created','record_comment',$4,'producer','{}',$5)`, tenant, project, eventID, reply, at)
	tx, err := db.BeginTx(ctx, nil)
	mustNotification(t, err)
	defer tx.Rollback()
	mustNotification(t, AppendFollowerNotificationsTx(ctx, tx, notificationtx.FollowerWrite{
		Event: notificationmodel.NotificationEvent{ID: eventID, Type: "work_item.comment_created", TenantID: tenant,
			ProjectID: project, ActorMemberID: "producer", OccurredAt: at},
		RecordID: record, CommentID: reply,
	}))
	mustNotification(t, tx.Commit())
	execNotification(t, db, `DELETE FROM record_assignees WHERE (tenant_id,project_id,member_id)=($1,$2,'lin')`, tenant, project)
	execNotification(t, db, `DELETE FROM project_members WHERE (tenant_id,project_id,member_id)=($1,$2,'lin')`, tenant, project)
	sender := &captureNotificationMailSender{}
	for range 2 {
		worked, err := service.DeliverNextNotificationMailAt(ctx, sender, now)
		mustNotification(t, err)
		if !worked {
			t.Fatal("expected both reply notices to be checked at delivery")
		}
	}
	mails := sender.drain()
	if len(mails) != 1 || mails[0].to != "zhou@example.test" || !strings.Contains(mails[0].body, "新回复") ||
		strings.Contains(mails[0].body, "仅限站内查看") {
		t.Fatalf("unexpected reply mail: %+v", mails)
	}
}

func TestNotificationMailEligibilityAccessMuteAndLimitsOnPostgres(t *testing.T) {
	db := openNotificationTestDB(t)
	ctx := t.Context()
	mustNotification(t, platformschema.SeedDemo(ctx, db))
	const tenant, project, record = platformschema.DemoTenantID, platformschema.DemoProjectID, "019b76da-a800-7e34-a779-9aa59db4f3b1"
	now := time.Date(2026, 6, 2, 12, 0, 0, 0, time.UTC)
	noticeAt := now.Add(-5 * time.Minute)

	suspendedOrg := false
	service := newMailTestService(t, db, func(_ context.Context, tx *sql.Tx, subject authz.Subject, permission string) (authz.Context[sql.Tx], error) {
		if suspendedOrg {
			return authz.Context[sql.Tx]{}, errs.Forbidden("organization_suspended", "组织已暂停")
		}
		return authz.NewTenantContext(tx, subject, subject.TenantID(), permission)
	})
	service.clock = clock.NewFixed(now.Add(-10 * time.Minute))
	sender := &captureNotificationMailSender{}

	enableInstant := func(memberID string, mutedProjects []string) {
		t.Helper()
		sub, err := authz.NewMemberSubject(tenant, memberID)
		mustNotification(t, err)
		_, err = service.UpdateMemberNotificationPreferences(ctx, sub, notificationbiz.UpdateMemberNotificationPreferencesInput{
			ExpectedRevision: 0, MutedKinds: []string{}, MutedProjectIDs: mutedProjects,
			Email: &notificationbiz.EmailNotificationPreferencesInput{Mode: "instant"},
		})
		mustNotification(t, err)
	}

	// 1. No verified address (work_email alone does not count): nothing sent and no error.
	execNotification(t, db, `UPDATE tenant_members SET work_email = 'only-work@example.test' WHERE (tenant_id, id) = ($1, 'fang')`, tenant)
	enableInstant("fang", []string{})
	seedPersonalAssignedNotice(t, db, tenant, project, record, "fang", noticeAt)
	worked, err := service.DeliverNextNotificationMailAt(ctx, sender, now)
	mustNotification(t, err)
	if !worked || len(sender.drain()) != 0 {
		t.Fatal("sent mail without verified account email")
	}

	// 2. Lost access before sending (removed from project_members).
	attachVerifiedEmail(t, db, tenant, "lin", "lin@example.test")
	enableInstant("lin", []string{})
	seedPersonalAssignedNotice(t, db, tenant, project, record, "lin", noticeAt)
	execNotification(t, db, `DELETE FROM record_assignees WHERE (tenant_id, project_id, member_id) = ($1, $2, 'lin')`, tenant, project)
	execNotification(t, db, `DELETE FROM project_members WHERE (tenant_id, project_id, member_id) = ($1, $2, 'lin')`, tenant, project)
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, now)
	mustNotification(t, err)
	if !worked || len(sender.drain()) != 0 {
		t.Fatal("sent mail after member lost project access")
	}

	// 3. Muted project checked at send time.
	attachVerifiedEmail(t, db, tenant, "chen", "chen@example.test")
	enableInstant("chen", []string{project})
	seedPersonalAssignedNotice(t, db, tenant, project, record, "chen", noticeAt)
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, now)
	mustNotification(t, err)
	if !worked || len(sender.drain()) != 0 {
		t.Fatal("sent mail for muted project")
	}

	// 4. Disabled member, temporary password lock, suspended organization, suspended user account, and agent.
	attachVerifiedEmail(t, db, tenant, "zhou", "zhou@example.test")
	enableInstant("zhou", []string{})

	// 4a. Disabled member.
	seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", noticeAt)
	execNotification(t, db, `UPDATE tenant_members SET disabled_at = $2 WHERE (tenant_id, id) = ($1, 'zhou')`, tenant, now)
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, now)
	mustNotification(t, err)
	if !worked || len(sender.drain()) != 0 {
		t.Fatal("sent mail to disabled member")
	}
	execNotification(t, db, `UPDATE tenant_members SET disabled_at = NULL WHERE (tenant_id, id) = ($1, 'zhou')`, tenant)

	// 4b. Temporary password lock (locked_until) must NOT stop mails.
	seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", noticeAt)
	execNotification(t, db, `UPDATE account_passwords SET locked_until = $2
		WHERE user_id = (SELECT user_id FROM tenant_members WHERE (tenant_id, id) = ($1, 'zhou'))`,
		tenant, now.Add(time.Hour))
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, now)
	mustNotification(t, err)
	if !worked || len(sender.drain()) != 1 {
		t.Fatal("temporary password lock stopped notification mail")
	}
	execNotification(t, db, `UPDATE account_passwords SET locked_until = NULL
		WHERE user_id = (SELECT user_id FROM tenant_members WHERE (tenant_id, id) = ($1, 'zhou'))`, tenant)

	// 4c. Suspended organization (via authorization gate) and suspended user account.
	seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", noticeAt)
	suspendedOrg = true
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, now)
	mustNotification(t, err)
	if !worked || len(sender.drain()) != 0 {
		t.Fatal("sent mail for suspended organization")
	}
	suspendedOrg = false

	seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", noticeAt)
	execNotification(t, db, `UPDATE users SET status = 'suspended', suspended_at = clock_timestamp()
		WHERE id = (SELECT user_id FROM tenant_members WHERE (tenant_id, id) = ($1, 'zhou'))`, tenant)
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, now)
	mustNotification(t, err)
	if !worked || len(sender.drain()) != 0 {
		t.Fatal("sent mail to suspended account")
	}
	execNotification(t, db, `UPDATE users SET status = 'active', suspended_at = NULL
		WHERE id = (SELECT user_id FROM tenant_members WHERE (tenant_id, id) = ($1, 'zhou'))`, tenant)

	// 4d. Agent member never receives e-mail.
	execNotification(t, db, `INSERT INTO tenant_members (tenant_id, id, kind, name) VALUES ($1, 'bot', 'agent', 'Bot')`, tenant)
	execNotification(t, db, `INSERT INTO member_notification_preferences (tenant_id, member_id, email_mode) VALUES ($1, 'bot', 'instant')`, tenant)
	seedPersonalAssignedNotice(t, db, tenant, project, record, "bot", noticeAt)
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, now)
	mustNotification(t, err)
	if !worked || len(sender.drain()) != 0 {
		t.Fatal("sent mail to agent member")
	}

	// 5. Daily limit of 100 mails per member and day: 100th sends, 101st is skipped and does not wait for tomorrow.
	shLoc, err := time.LoadLocation("Asia/Shanghai")
	mustNotification(t, err)
	today := now.In(shLoc).Format("2006-01-02")
	execNotification(t, db, `UPDATE member_notification_preferences
		SET email_sent_day = $2::date, email_sent_count = 99
		WHERE (tenant_id, member_id) = ($1, 'zhou')`, tenant, today)
	seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", noticeAt)
	seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", noticeAt.Add(time.Second))

	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, now)
	mustNotification(t, err)
	if !worked || len(sender.drain()) != 1 {
		t.Fatal("100th mail of the day did not send")
	}
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, now)
	mustNotification(t, err)
	if !worked || len(sender.drain()) != 0 {
		t.Fatal("101st mail of the day was sent")
	}
	// Advancing to the next day must NOT send the skipped 101st notice.
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, now.Add(20*time.Hour))
	mustNotification(t, err)
	if worked || len(sender.drain()) != 0 {
		t.Fatal("excess notice waited instead of being dropped")
	}
}

func TestNotificationMailRetryConcurrencyFairnessAndNoLeakOnPostgres(t *testing.T) {
	db := openNotificationTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	mustNotification(t, platformschema.SeedDemo(ctx, db))
	const tenant, project, record = platformschema.DemoTenantID, platformschema.DemoProjectID, "019b76da-a800-7e34-a779-9aa59db4f3b1"
	const secretTitle = "机密标题-绝不出现在日志"
	execNotification(t, db, `UPDATE records SET title = $3 WHERE (tenant_id, project_id, id) = ($1, $2, $4::uuid)`,
		tenant, project, secretTitle, record)
	attachVerifiedEmail(t, db, tenant, "zhou", "secret.zhou@example.test")
	attachVerifiedEmail(t, db, tenant, "chen", "chen@example.test")

	now := time.Date(2026, 6, 3, 10, 0, 0, 0, time.UTC)
	fixedClock := clock.NewFixed(now.Add(-25 * time.Hour))
	service := newMailTestService(t, db, nil)
	service.clock = fixedClock
	replica := newMailTestService(t, db, nil)
	replica.clock = fixedClock
	for _, m := range []string{"zhou", "chen"} {
		sub, err := authz.NewMemberSubject(tenant, m)
		mustNotification(t, err)
		_, err = service.UpdateMemberNotificationPreferences(ctx, sub, notificationbiz.UpdateMemberNotificationPreferencesInput{
			ExpectedRevision: 0, MutedKinds: []string{}, MutedProjectIDs: []string{},
			Email: &notificationbiz.EmailNotificationPreferencesInput{Mode: "instant"},
		})
		mustNotification(t, err)
	}

	n1 := seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", now.Add(-5*time.Minute))

	// 1. SMTP error retries with backoff and never leaks email address or title in error or logs.
	logs := &logCaptureHandler{}
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(logs))
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	failingSender := &captureNotificationMailSender{
		sendErr: fmt.Errorf("550 rejected %s for %s", "secret.zhou@example.test", secretTitle),
	}
	worked, err := service.DeliverNextNotificationMailAt(ctx, failingSender, now)
	if !worked || !errors.Is(err, smtpmail.ErrDelivery) {
		t.Fatalf("got worked=%t err=%v, want true and smtpmail.ErrDelivery", worked, err)
	}
	diag := fmt.Sprint(telemetry.ErrorLogAttrs(err))
	if strings.Contains(err.Error(), "secret.zhou@example.test") || strings.Contains(err.Error(), secretTitle) ||
		strings.Contains(logs.text(), "secret.zhou@example.test") || strings.Contains(logs.text(), secretTitle) ||
		strings.Contains(diag, "secret.zhou@example.test") || strings.Contains(diag, secretTitle) {
		t.Fatalf("sensitive info leaked: err=%v logs=%s diag=%s", err, logs.text(), diag)
	}

	// Before retry backoff (5s): not claimed.
	okSender := &captureNotificationMailSender{}
	worked, err = service.DeliverNextNotificationMailAt(ctx, okSender, now.Add(4*time.Second))
	mustNotification(t, err)
	if worked {
		t.Fatal("retried before backoff elapsed")
	}

	// At retry backoff (5s): succeeds.
	worked, err = service.DeliverNextNotificationMailAt(ctx, okSender, now.Add(5*time.Second))
	mustNotification(t, err)
	if !worked || len(okSender.drain()) != 1 {
		t.Fatal("retry after backoff did not succeed")
	}
	var status string
	mustNotification(t, db.QueryRowContext(ctx, `SELECT status FROM member_notification_mail_deliveries WHERE (tenant_id, notification_id) = ($1, $2)`, tenant, n1).Scan(&status))
	if status != "sent" {
		t.Fatalf("status = %q, want sent", status)
	}

	// 2. Two workers: Worker 1 holds a committed claim during slow SMTP; Worker 2 skips it and delivers another member's notice.
	seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", now.Add(-4*time.Minute))
	seedPersonalAssignedNotice(t, db, tenant, project, record, "chen", now.Add(-3*time.Minute))
	started := make(chan string, 1)
	release := make(chan struct{})
	done := make(chan error, 1)
	slowSender := &captureNotificationMailSender{
		hook: func(_ context.Context, to, _, _ string) error {
			started <- to
			<-release
			return nil
		},
	}
	go func() {
		_, err := service.DeliverNextNotificationMailAt(ctx, slowSender, now.Add(10*time.Second))
		done <- err
	}()
	var firstTo string
	select {
	case firstTo = <-started:
	case err := <-done:
		t.Fatalf("first worker finished before SMTP: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	secondSender := &captureNotificationMailSender{}
	worked, err = replica.DeliverNextNotificationMailAt(ctx, secondSender, now.Add(10*time.Second))
	mustNotification(t, err)
	if !worked {
		t.Fatal("second worker was blocked by first worker's slow recipient")
	}
	secondMails := secondSender.drain()
	if len(secondMails) != 1 || secondMails[0].to == firstTo {
		t.Fatalf("second worker duplicated recipient %q: %+v", firstTo, secondMails)
	}
	// Third concurrent claim finds nothing left to send.
	worked, err = replica.DeliverNextNotificationMailAt(ctx, secondSender, now.Add(10*time.Second))
	mustNotification(t, err)
	if worked {
		t.Fatal("third worker claimed an already-leased notice")
	}
	close(release)
	mustNotification(t, <-done)

	// 3. SMTP failure past 24 hours gives up as failed/expired.
	nExpiring := seedPersonalAssignedNotice(t, db, tenant, project, record, "chen", now.Add(-24*time.Hour+3*time.Second))
	worked, err = service.DeliverNextNotificationMailAt(ctx, failingSender, now)
	if !worked || !errors.Is(err, smtpmail.ErrDelivery) {
		t.Fatalf("expiring failure = worked:%t err:%v", worked, err)
	}
	var failReason string
	mustNotification(t, db.QueryRowContext(ctx, `SELECT status, COALESCE(failure_reason, '') FROM member_notification_mail_deliveries WHERE (tenant_id, notification_id) = ($1, $2)`,
		tenant, nExpiring).Scan(&status, &failReason))
	if status != "failed" || failReason != "expired" {
		t.Fatalf("expired retry settled as (%q, %q), want (failed, expired)", status, failReason)
	}

	// 4. Organization fairness: a second tenant gets a turn ahead of demo's second notice.
	const otherTenant = "org-fair"
	execNotification(t, db, `INSERT INTO tenants (id, slug, name) VALUES ($1, $1, 'Fair Org')`, otherTenant)
	otherSub := seedNotificationMember(t, db, otherTenant, "alice")
	attachVerifiedEmail(t, db, otherTenant, "alice", "alice@other.test")
	_, err = service.UpdateMemberNotificationPreferences(ctx, otherSub, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 0, MutedKinds: []string{}, MutedProjectIDs: []string{},
		Email: &notificationbiz.EmailNotificationPreferencesInput{Mode: "instant"},
	})
	mustNotification(t, err)
	fairNow := now.Add(time.Hour)
	seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", fairNow.Add(-5*time.Minute))
	seedPersonalAssignedNotice(t, db, tenant, project, record, "chen", fairNow.Add(-4*time.Minute))
	otherNoticeID, err := platformid.NewString()
	mustNotification(t, err)
	execNotification(t, db, `INSERT INTO member_notifications (tenant_id, id, recipient_member_id, kind, created_at, latest_at)
		VALUES ($1, $2, 'alice', 'node_consent_revoked', $3, $3)`, otherTenant, otherNoticeID, fairNow.Add(-3*time.Minute))

	fairSender := &captureNotificationMailSender{}
	worked, err = service.DeliverNextNotificationMailAt(ctx, fairSender, fairNow)
	mustNotification(t, err)
	firstFair := fairSender.drain()
	if !worked || len(firstFair) != 1 || firstFair[0].to != "alice@other.test" {
		t.Fatalf("expected least-recently-served org (%s) first, got %+v", otherTenant, firstFair)
	}
}

func TestNotificationMailPoisonedTwoOrgsAndLivePrefsChangeOnPostgres(t *testing.T) {
	db := openNotificationTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	mustNotification(t, platformschema.SeedDemo(ctx, db))
	const (
		tenant         = platformschema.DemoTenantID
		project        = platformschema.DemoProjectID
		healthyRecord  = "019b76da-a800-7e34-a779-9aa59db4f3b1"
		poisonedRecord = "019b76da-a800-7ace-b016-428607d88f5c"
	)
	now := time.Date(2026, 6, 4, 10, 0, 0, 0, time.UTC)
	execNotification(t, db, `UPDATE records SET deleted_at = $3, record_recycle_stamp = gen_random_uuid()
		WHERE (tenant_id, project_id, id) = ($1, $2, $4::uuid)`,
		tenant, project, now.Add(-10*time.Minute), poisonedRecord)

	service := newMailTestService(t, db, nil)
	fixedClock := clock.NewFixed(now.Add(-10 * time.Minute))
	service.clock = fixedClock
	service.collaborators.Inbox.RecycleLinkVisible = func(_ context.Context, _ *sql.Tx, _ authz.Subject, _, recordID, _ string) (bool, error) {
		if recordID == poisonedRecord {
			return false, errors.New("poisoned-secret-title-leak")
		}
		return false, nil
	}

	zhou, err := authz.NewMemberSubject(tenant, "zhou")
	mustNotification(t, err)
	attachVerifiedEmail(t, db, tenant, "zhou", "zhou@example.test")
	_, err = service.UpdateMemberNotificationPreferences(ctx, zhou, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 0, MutedKinds: []string{}, MutedProjectIDs: []string{},
		Email: &notificationbiz.EmailNotificationPreferencesInput{Mode: notificationmodel.EmailModeInstant},
	})
	mustNotification(t, err)

	// 1. Poisoned instant notice fails with sanitized error, stops after bounded tries,
	// and never blocks another healthy notice for the same member.
	nPoison := seedDeletedFollowedNotice(t, db, tenant, project, poisonedRecord, "zhou", now.Add(-5*time.Minute))
	seedPersonalAssignedNotice(t, db, tenant, project, healthyRecord, "zhou", now.Add(-4*time.Minute))

	sender := &captureNotificationMailSender{}
	worked, err := service.DeliverNextNotificationMailAt(ctx, sender, now)
	if !worked || !errors.Is(err, errNotificationMailRender) || strings.Contains(err.Error(), "poisoned-secret-title-leak") {
		t.Fatalf("poisoned attempt 1 = worked:%t err:%v", worked, err)
	}
	// While nPoison is waiting on backoff, the member's healthy notice is delivered immediately.
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, now)
	mustNotification(t, err)
	if !worked || len(sender.drain()) != 1 {
		t.Fatal("poisoned notice blocked healthy notice for the same member")
	}
	// Exhaust the bounded retry limit on nPoison.
	step := now
	for attempt := 2; attempt <= notificationMailMaxRenderAttempts; attempt++ {
		step = step.Add(3 * time.Minute)
		worked, err = service.DeliverNextNotificationMailAt(ctx, sender, step)
		if !worked || !errors.Is(err, errNotificationMailRender) {
			t.Fatalf("poisoned attempt %d = worked:%t err:%v", attempt, worked, err)
		}
	}
	var status, reason string
	mustNotification(t, db.QueryRowContext(ctx, `SELECT status, COALESCE(failure_reason, '')
		FROM member_notification_mail_deliveries WHERE (tenant_id, notification_id) = ($1, $2)`,
		tenant, nPoison).Scan(&status, &reason))
	if status != "failed" || reason != "render_error" {
		t.Fatalf("poisoned notice settled as (%q, %q), want (failed, render_error)", status, reason)
	}
	// After hitting the cap it is never claimed again.
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, step.Add(10*time.Minute))
	mustNotification(t, err)
	if worked {
		t.Fatal("poisoned notice was retried beyond bounded attempts")
	}

	// 2. Poisoned notice in a daily digest does not block healthy notices in the same digest.
	chen, err := authz.NewMemberSubject(tenant, "chen")
	mustNotification(t, err)
	attachVerifiedEmail(t, db, tenant, "chen", "chen@example.test")
	dailyStart := time.Date(2026, 6, 5, 0, 0, 0, 0, time.UTC) // 08:00 Asia/Shanghai
	dailyDue := time.Date(2026, 6, 5, 1, 0, 0, 0, time.UTC)   // 09:00 Asia/Shanghai
	fixedClock.Set(dailyStart)
	hour9 := 9
	_, err = service.UpdateMemberNotificationPreferences(ctx, chen, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 0, MutedKinds: []string{}, MutedProjectIDs: []string{},
		Email: &notificationbiz.EmailNotificationPreferencesInput{Mode: "daily", DailyHour: &hour9},
	})
	mustNotification(t, err)
	seedDeletedFollowedNotice(t, db, tenant, project, poisonedRecord, "chen", dailyStart.Add(10*time.Minute))
	seedPersonalAssignedNotice(t, db, tenant, project, healthyRecord, "chen", dailyStart.Add(20*time.Minute))

	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, dailyDue)
	mustNotification(t, err)
	mails := sender.drain()
	if !worked || len(mails) != 1 || !strings.Contains(mails[0].subject, "1") || !strings.Contains(mails[0].body, "山路相遇") {
		t.Fatalf("daily digest with one poisoned notice = %+v", mails)
	}

	// 3. Preference change during in-flight daily SMTP: changing dailyHour from 9 to 10
	// still advances email_since_at (no duplicates) and schedules at 10:00.
	day2Due := time.Date(2026, 6, 6, 1, 0, 0, 0, time.UTC) // 09:00 Asia/Shanghai
	seedPersonalAssignedNotice(t, db, tenant, project, healthyRecord, "chen", day2Due.Add(-15*time.Minute))
	hour10 := 10
	livePrefsSender := &captureNotificationMailSender{
		hook: func(hookCtx context.Context, _, _, _ string) error {
			fixedClock.Set(day2Due.Add(2 * time.Second))
			_, updateErr := service.UpdateMemberNotificationPreferences(hookCtx, chen, notificationbiz.UpdateMemberNotificationPreferencesInput{
				ExpectedRevision: 1, MutedKinds: []string{}, MutedProjectIDs: []string{},
				Email: &notificationbiz.EmailNotificationPreferencesInput{Mode: "daily", DailyHour: &hour10},
			})
			return updateErr
		},
	}
	worked, err = service.DeliverNextNotificationMailAt(ctx, livePrefsSender, day2Due)
	mustNotification(t, err)
	if !worked || len(livePrefsSender.drain()) != 1 {
		t.Fatal("daily mail did not send while preferences updated in flight")
	}
	var nextAt time.Time
	mustNotification(t, db.QueryRowContext(ctx, `SELECT email_daily_next_at FROM member_notification_preferences
		WHERE (tenant_id, member_id) = ($1, 'chen')`, tenant).Scan(&nextAt))
	wantHour10 := time.Date(2026, 6, 6, 2, 0, 0, 0, time.UTC) // 10:00 Asia/Shanghai
	if !nextAt.UTC().Equal(wantHour10) {
		t.Fatalf("next daily run after live dailyHour update = %v, want %v", nextAt.UTC(), wantHour10)
	}
	// At 10:00 Asia/Shanghai, previously sent notice must NOT be duplicated.
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, wantHour10)
	mustNotification(t, err)
	if !worked || len(sender.drain()) != 0 {
		t.Fatal("daily mail duplicated notice after live dailyHour update")
	}

	// 4. Member of two organizations: one user account gets separate org-branded mails
	// and links; disabling membership in org A does not stop org B.
	const orgTwo = "org-two"
	execNotification(t, db, `INSERT INTO tenants (id, slug, name) VALUES ($1, $1, '二号组织')`, orgTwo)
	var zhouUserID string
	mustNotification(t, db.QueryRowContext(ctx, `SELECT user_id FROM tenant_members WHERE (tenant_id, id) = ($1, 'zhou')`, tenant).Scan(&zhouUserID))
	execNotification(t, db, `INSERT INTO tenant_members (tenant_id, id, user_id, name) VALUES ($1, 'zhou', $2::uuid, '周')`, orgTwo, zhouUserID)
	zhouTwo, err := authz.NewMemberSubject(orgTwo, "zhou")
	mustNotification(t, err)
	orgTime := time.Date(2026, 6, 7, 10, 0, 0, 0, time.UTC)
	fixedClock.Set(orgTime.Add(-10 * time.Minute))
	_, err = service.UpdateMemberNotificationPreferences(ctx, zhouTwo, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 0, MutedKinds: []string{}, MutedProjectIDs: []string{},
		Email: &notificationbiz.EmailNotificationPreferencesInput{Mode: notificationmodel.EmailModeInstant},
	})
	mustNotification(t, err)
	execNotification(t, db, `UPDATE tenant_members SET disabled_at = $2 WHERE (tenant_id, id) = ($1, 'zhou')`, tenant, orgTime)
	seedPersonalAssignedNotice(t, db, tenant, project, healthyRecord, "zhou", orgTime.Add(-5*time.Minute))
	otherID, err := platformid.NewString()
	mustNotification(t, err)
	execNotification(t, db, `INSERT INTO member_notifications (tenant_id, id, recipient_member_id, kind, created_at, latest_at)
		VALUES ($1, $2, 'zhou', 'node_consent_revoked', $3, $3)`, orgTwo, otherID, orgTime.Add(-5*time.Minute))

	var gotTwoOrg []sentNotificationMail
	for range 5 {
		worked, err = service.DeliverNextNotificationMailAt(ctx, sender, orgTime)
		mustNotification(t, err)
		if !worked {
			break
		}
		gotTwoOrg = append(gotTwoOrg, sender.drain()...)
	}
	if len(gotTwoOrg) != 1 || gotTwoOrg[0].to != "zhou@example.test" ||
		!strings.Contains(gotTwoOrg[0].subject, "[二号组织]") ||
		!strings.Contains(gotTwoOrg[0].body, "https://org-two.ones.example.test") {
		t.Fatalf("unexpected two-org delivery = %+v", gotTwoOrg)
	}
}

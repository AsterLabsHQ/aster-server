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
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/pkg/smtpmail"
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
		t.Fatalf("fall-back repeated hour next = %v, want %v", afterOneAM, wantNextDayOneAM)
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

func TestNotificationMailInstantLifecycleOnPostgres(t *testing.T) {
	db := openNotificationTestDB(t)
	ctx := t.Context()
	mustNotification(t, platformschema.SeedDemo(ctx, db))
	const tenant, project, record = platformschema.DemoTenantID, platformschema.DemoProjectID, "019b76da-a800-7e34-a779-9aa59db4f3b1"
	zhou, err := authz.NewMemberSubject(tenant, "zhou")
	mustNotification(t, err)
	attachVerifiedEmail(t, db, tenant, "zhou", "zhou@example.test")

	service := newMailTestService(t, db, nil)
	_, err = service.UpdateMemberNotificationPreferences(ctx, zhou, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 0,
		MutedKinds:       []string{},
		MutedProjectIDs:  []string{},
		Email:            &notificationbiz.EmailNotificationPreferencesInput{Mode: notificationmodel.EmailModeInstant},
	})
	mustNotification(t, err)

	sender := &captureNotificationMailSender{}
	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	n1 := seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", base)
	nRead := seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", base)
	nOld := seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", base.Add(-25*time.Hour))
	_ = nOld

	// Before 2 minutes: nothing is sent.
	worked, err := service.DeliverNextNotificationMailAt(ctx, sender, base.Add(119*time.Second))
	mustNotification(t, err)
	if worked || len(sender.drain()) != 0 {
		t.Fatal("sent instant mail before 2-minute delay")
	}

	// Read one notice before 2 minutes: it must never be mailed.
	execNotification(t, db, `UPDATE member_notifications SET read_at = $3 WHERE (tenant_id, id) = ($1, $2)`,
		tenant, nRead, base.Add(90*time.Second))

	// At exactly 2 minutes: n1 is sent (old and read notices are ignored).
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
		t.Fatal("sent old or read notice")
	}

	// Merge moves latest_at forward: must wait 10 minutes after last mail (sent at base+2m -> due at base+12m).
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

	service := newMailTestService(t, db, nil)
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

	// Pin both schedules before DST spring-forward (2026-03-07):
	// Asia/Shanghai 09:00 = 01:00 UTC; America/New_York 09:00 EST = 14:00 UTC.
	shDay1 := time.Date(2026, 3, 7, 1, 0, 0, 0, time.UTC)
	nyDay1 := time.Date(2026, 3, 7, 14, 0, 0, 0, time.UTC)
	execNotification(t, db, `UPDATE member_notification_preferences SET email_daily_next_at = $3 WHERE (tenant_id, member_id) = ($1, $2)`, tenant, "zhou", shDay1)
	execNotification(t, db, `UPDATE member_notification_preferences SET email_daily_next_at = $3 WHERE (tenant_id, member_id) = ($1, $2)`, tenant, "chen", nyDay1)

	// Seed 55 unread notices for zhou (tests >50 truncation) and 0 for chen on day 1 (tests no empty mail).
	for i := range 55 {
		seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", shDay1.Add(-time.Duration(60-i)*time.Minute))
	}

	sender := &captureNotificationMailSender{}
	// At 01:00 UTC (09:00 Asia/Shanghai), only zhou runs.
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

	// Next day for zhou with no new notices sends nothing (previous 55 are already behind cursor).
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, shDay1.Add(24*time.Hour))
	mustNotification(t, err)
	if !worked || len(sender.drain()) != 0 {
		t.Fatal("daily mail re-sent old unread notices with no news")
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

	// 4. Disabled member, locked account, suspended user account, and suspended organization.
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

	// 4b. Locked account.
	seedPersonalAssignedNotice(t, db, tenant, project, record, "zhou", noticeAt)
	execNotification(t, db, `UPDATE account_passwords SET locked_until = $2
		WHERE user_id = (SELECT user_id FROM tenant_members WHERE (tenant_id, id) = ($1, 'zhou'))`,
		tenant, now.Add(time.Hour))
	worked, err = service.DeliverNextNotificationMailAt(ctx, sender, now)
	mustNotification(t, err)
	if !worked || len(sender.drain()) != 0 {
		t.Fatal("sent mail to locked account")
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

	service := newMailTestService(t, db, nil)
	replica := newMailTestService(t, db, nil)
	for _, m := range []string{"zhou", "chen"} {
		sub, err := authz.NewMemberSubject(tenant, m)
		mustNotification(t, err)
		_, err = service.UpdateMemberNotificationPreferences(ctx, sub, notificationbiz.UpdateMemberNotificationPreferencesInput{
			ExpectedRevision: 0, MutedKinds: []string{}, MutedProjectIDs: []string{},
			Email: &notificationbiz.EmailNotificationPreferencesInput{Mode: "instant"},
		})
		mustNotification(t, err)
	}

	now := time.Date(2026, 6, 3, 10, 0, 0, 0, time.UTC)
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
	if strings.Contains(err.Error(), "secret.zhou@example.test") || strings.Contains(err.Error(), secretTitle) ||
		strings.Contains(logs.text(), "secret.zhou@example.test") || strings.Contains(logs.text(), secretTitle) {
		t.Fatalf("sensitive info leaked: err=%v logs=%s", err, logs.text())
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
	firstTo := <-started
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

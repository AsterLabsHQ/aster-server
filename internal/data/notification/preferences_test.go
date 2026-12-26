package notification

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/clock"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func TestMutedNotificationsAcceptOnlyKindsThatMayWait(t *testing.T) {
	update := func(kinds, projects []string) error {
		_, err := mutedNotifications(notificationbiz.UpdateMemberNotificationPreferencesInput{MutedKinds: kinds, MutedProjectIDs: projects})
		return err
	}
	got, err := mutedNotifications(notificationbiz.UpdateMemberNotificationPreferencesInput{
		MutedKinds: []string{"work_item_due", "agent_failed", "work_item_due"}, MutedProjectIDs: []string{"b", "a", "b"},
	})
	if err != nil || !slices.Equal(got.MutedKinds, []string{"agent_failed", "work_item_due"}) || !slices.Equal(got.MutedProjectIDs, []string{"a", "b"}) {
		t.Fatalf("muted lists %+v, %v", got, err)
	}
	for _, kind := range []string{"comment_mention", "comment_reply", "space_access_review", "agent_question", "unknown"} {
		if err := update([]string{kind}, []string{}); !errs.HasCode(err, "invalid_notification_preferences") {
			t.Errorf("muted %s: %v", kind, err)
		}
	}
	many := make([]string, notificationmodel.MaxMutedNotificationProjects+1)
	for i := range many {
		many[i] = fmt.Sprintf("project-%d", i)
	}
	for _, projects := range [][]string{nil, {"bad id"}, many} {
		if err := update([]string{}, projects); !errs.HasCode(err, "invalid_notification_preferences") {
			t.Errorf("muted %d projects: %v", len(projects), err)
		}
	}
}

func TestMemberNotificationPreferencesOnPostgres(t *testing.T) {
	db := openNotificationTestDB(t)
	ctx := t.Context()

	const tenant, space, project = "pref-tenant", "space", "project"
	execNotification(t, db, `INSERT INTO tenants (id,slug,name) VALUES ($1,$1,$1)`, tenant)
	member := seedNotificationMember(t, db, tenant, "member")
	applicant := seedNotificationMember(t, db, tenant, "applicant")
	execNotification(t, db, `INSERT INTO spaces (tenant_id,id,name) VALUES ($1,$2,$2)`, tenant, space)
	execNotification(t, db, `INSERT INTO projects (tenant_id,id,name,space_id) VALUES ($1,$2,$2,$3)`, tenant, project, space)
	execNotification(t, db, `INSERT INTO project_members (tenant_id,project_id,member_id,role) VALUES ($1,$2,$3,'editor')`,
		tenant, project, member.MemberID())
	seedNotificationChannelRun(t, db, tenant, project, member.MemberID())

	var permissions []string
	service := NewService(platformdb.NewTxManager(db), ChannelConfig{}, ChannelCollaborators{Inbox: InboxCollaborators{
		Authorize: func(_ context.Context, tx *sql.Tx, subject authz.Subject, permission string) (authz.Context[sql.Tx], error) {
			permissions = append(permissions, permission)
			return authz.NewTenantContext(tx, subject, subject.TenantID(), permission)
		},
	}})
	fixedClock := clock.NewFixed(time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC))
	service.clock = fixedClock

	// Default read must not create a row.
	got, err := service.MemberNotificationPreferences(ctx, member)
	mustNotification(t, err)
	if got.Revision != 0 || len(got.MutedKinds) != 0 || len(got.MutedProjectIDs) != 0 {
		t.Fatalf("unexpected default preferences: %+v", got)
	}
	var rowCount int
	mustNotification(t, db.QueryRowContext(ctx, `SELECT count(*) FROM member_notification_preferences WHERE (tenant_id,member_id)=($1,$2)`,
		tenant, member.MemberID()).Scan(&rowCount))
	if rowCount != 0 {
		t.Fatalf("GET created a preferences row: %d", rowCount)
	}

	// Updating with non-zero revision before first save conflicts.
	muted := []string{"space_access_result", "node_consent_revoked", "metric_digest"}
	_, err = service.UpdateMemberNotificationPreferences(ctx, member, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 1, MutedKinds: muted, MutedProjectIDs: []string{},
	})
	if !errs.HasCode(err, "stale_notification_preferences") {
		t.Fatalf("expected revision conflict for non-existent row, got: %v", err)
	}
	if !slices.Equal(permissions, []string{"member_notification_preferences.read", "member_notification_preferences.update"}) {
		t.Fatalf("preference permissions = %v", permissions)
	}

	// First save succeeds at revision 1.
	saved, err := service.UpdateMemberNotificationPreferences(ctx, member, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 0, MutedKinds: muted, MutedProjectIDs: []string{project},
	})
	mustNotification(t, err)
	if saved.Revision != 1 || len(saved.MutedKinds) != 3 || !slices.Equal(saved.MutedProjectIDs, []string{project}) {
		t.Fatalf("unexpected saved preferences: %+v", saved)
	}

	// Stale revision 0 now conflicts.
	_, err = service.UpdateMemberNotificationPreferences(ctx, member, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 0, MutedKinds: muted, MutedProjectIDs: []string{},
	})
	if !errs.HasCode(err, "stale_notification_preferences") {
		t.Fatalf("expected stale revision conflict, got: %v", err)
	}

	// Mandatory space_access_review still delivers when the result is muted;
	// space_access_result, metric_digest, and node_consent_revoked are suppressed.
	execNotification(t, db, `INSERT INTO space_access_requests (tenant_id,space_id,id,applicant_member_id,reason,idempotency_key,status,created_at)
		VALUES ($1,$2,'01965555-0000-7000-8000-000000000001',$3,'加入空间','request-1','pending',$4)`, tenant, space, applicant.MemberID(), time.Now().UTC())
	execNotification(t, db, `INSERT INTO space_access_request_recipients (tenant_id,space_id,request_id,member_id)
		VALUES ($1,$2,'01965555-0000-7000-8000-000000000001',$3)`, tenant, space, member.MemberID())
	tx, err := db.BeginTx(ctx, nil)
	mustNotification(t, err)
	defer tx.Rollback()
	mustNotification(t, Writer().AppendSpaceAccess(ctx, tx, notificationmodel.SpaceAccessNotificationWrite{
		TenantID: tenant, SpaceID: space, RequestID: "01965555-0000-7000-8000-000000000001",
		Kind: notificationmodel.SpaceAccessReviewNotification, Recipients: []string{member.MemberID()}, OccurredAt: time.Now().UTC(),
	}))
	mustNotification(t, Writer().AppendSpaceAccess(ctx, tx, notificationmodel.SpaceAccessNotificationWrite{
		TenantID: tenant, SpaceID: space, RequestID: "01965555-0000-7000-8000-000000000001",
		Kind: notificationmodel.SpaceAccessResultNotification, Recipients: []string{member.MemberID()}, OccurredAt: time.Now().UTC(),
	}))
	digestCount, err := Writer().EnqueueMetricDigestInbox(ctx, tx, notificationmodel.MetricDigestInboxWrite{
		TenantID: tenant, ProjectID: project, RunID: "run", Recipients: []string{member.MemberID()},
	})
	mustNotification(t, err)
	if digestCount != 0 {
		t.Fatalf("muted/disabled metric digest delivered %d rows", digestCount)
	}
	mustNotification(t, Writer().NotifyNodeConsentRevoked(ctx, tx, tenant, []string{member.MemberID()}))
	mustNotification(t, tx.Commit())

	var reviewCount, resultCount, consentCount int
	mustNotification(t, db.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE kind='space_access_review'),
		count(*) FILTER (WHERE kind='space_access_result'),
		count(*) FILTER (WHERE kind='node_consent_revoked')
		FROM member_notifications WHERE (tenant_id,recipient_member_id)=($1,$2)`,
		tenant, member.MemberID()).Scan(&reviewCount, &resultCount, &consentCount))
	if reviewCount != 1 || resultCount != 0 || consentCount != 0 {
		t.Fatalf("preferences filter mismatch: review=%d result=%d consent=%d", reviewCount, resultCount, consentCount)
	}

	// Second save replaces the whole object and advances revision to 2.
	replaced, err := service.UpdateMemberNotificationPreferences(ctx, member, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 1, MutedKinds: []string{}, MutedProjectIDs: []string{},
	})
	mustNotification(t, err)
	if replaced.Revision != 2 || len(replaced.MutedKinds) != 0 || len(replaced.MutedProjectIDs) != 0 ||
		replaced.Email.Mode != notificationmodel.EmailModeOff || replaced.Email.Address != "" {
		t.Fatalf("unexpected replaced preferences: %+v", replaced)
	}
	readBack, err := service.MemberNotificationPreferences(ctx, member)
	mustNotification(t, err)
	if readBack.Revision != 2 || len(readBack.MutedKinds) != 0 || len(readBack.MutedProjectIDs) != 0 ||
		readBack.Email.Mode != notificationmodel.EmailModeOff || readBack.Email.TimeZone != "Asia/Shanghai" ||
		readBack.Email.DailyHour != 9 || readBack.Email.Address != "" {
		t.Fatalf("read back mismatch: %+v", readBack)
	}

	// Attaching a verified email contact exposes its masked form on read and update.
	execNotification(t, db, `INSERT INTO account_contacts (user_id, kind, normalized_value, verified_at)
		SELECT user_id, 'email', 'alice@example.test', statement_timestamp()
		FROM tenant_members WHERE (tenant_id, id) = ($1, $2)`, tenant, member.MemberID())
	withAddress, err := service.MemberNotificationPreferences(ctx, member)
	mustNotification(t, err)
	if withAddress.Email.Address != "a***@example.test" {
		t.Fatalf("masked address = %q, want a***@example.test", withAddress.Email.Address)
	}

	// Updating with email persists mode, kinds, timeZone, and dailyHour.
	ny := "America/New_York"
	hour := 7
	savedEmail, err := service.UpdateMemberNotificationPreferences(ctx, member, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 2,
		MutedKinds:       []string{},
		MutedProjectIDs:  []string{},
		Email: &notificationbiz.EmailNotificationPreferencesInput{
			Mode:      notificationmodel.EmailModeDaily,
			Kinds:     []string{"work_item_assigned", "comment_mention", "work_item_assigned"},
			TimeZone:  &ny,
			DailyHour: &hour,
		},
	})
	mustNotification(t, err)
	if savedEmail.Revision != 3 || savedEmail.Email.Mode != notificationmodel.EmailModeDaily ||
		!slices.Equal(savedEmail.Email.Kinds, []string{"comment_mention", "work_item_assigned"}) ||
		savedEmail.Email.TimeZone != ny || savedEmail.Email.DailyHour != hour ||
		savedEmail.Email.Address != "a***@example.test" {
		t.Fatalf("unexpected saved email preferences: %+v", savedEmail)
	}

	// Updating without email preserves the stored email configuration and cutoff.
	dailySwitchAt := fixedClock.Now()
	readSinceAt := func() sql.NullTime {
		t.Helper()
		var since sql.NullTime
		mustNotification(t, db.QueryRowContext(ctx, `SELECT email_since_at FROM member_notification_preferences WHERE (tenant_id,member_id)=($1,$2)`,
			tenant, member.MemberID()).Scan(&since))
		return since
	}
	if since := readSinceAt(); !since.Valid || !since.Time.UTC().Equal(dailySwitchAt) {
		t.Fatalf("daily email_since_at = %v, want %v", since, dailySwitchAt)
	}
	fixedClock.Advance(10 * time.Minute)
	keptEmail, err := service.UpdateMemberNotificationPreferences(ctx, member, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 3,
		MutedKinds:       []string{"work_item_due"},
		MutedProjectIDs:  []string{},
	})
	mustNotification(t, err)
	if keptEmail.Revision != 4 || !slices.Equal(keptEmail.MutedKinds, []string{"work_item_due"}) ||
		keptEmail.Email.Mode != notificationmodel.EmailModeDaily ||
		!slices.Equal(keptEmail.Email.Kinds, []string{"comment_mention", "work_item_assigned"}) ||
		keptEmail.Email.TimeZone != ny || keptEmail.Email.DailyHour != hour {
		t.Fatalf("update without email overwrote stored email config: %+v", keptEmail)
	}
	if since := readSinceAt(); !since.Valid || !since.Time.UTC().Equal(dailySwitchAt) {
		t.Fatalf("update without email moved email_since_at = %v, want %v", since, dailySwitchAt)
	}

	// Switching to instant records the switch time; changing other settings keeps it.
	fixedClock.Advance(10 * time.Minute)
	instantSwitchAt := fixedClock.Now()
	_, err = service.UpdateMemberNotificationPreferences(ctx, member, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 4,
		MutedKinds:       []string{},
		MutedProjectIDs:  []string{},
		Email:            &notificationbiz.EmailNotificationPreferencesInput{Mode: notificationmodel.EmailModeInstant},
	})
	mustNotification(t, err)
	if since := readSinceAt(); !since.Valid || !since.Time.UTC().Equal(instantSwitchAt) {
		t.Fatalf("instant email_since_at = %v, want %v", since, instantSwitchAt)
	}
	fixedClock.Advance(15 * time.Minute)
	_, err = service.UpdateMemberNotificationPreferences(ctx, member, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 5,
		MutedKinds:       []string{},
		MutedProjectIDs:  []string{},
		Email:            &notificationbiz.EmailNotificationPreferencesInput{Mode: notificationmodel.EmailModeInstant, Kinds: []string{"comment_mention"}},
	})
	mustNotification(t, err)
	if since := readSinceAt(); !since.Valid || !since.Time.UTC().Equal(instantSwitchAt) {
		t.Fatalf("changing instant kinds moved email_since_at = %v, want %v", since, instantSwitchAt)
	}
}

func TestEmailNotificationPreferencesValidation(t *testing.T) {
	strPtr := func(s string) *string { return &s }
	intPtr := func(v int) *int { return &v }
	checkInvalid := func(name string, email *notificationbiz.EmailNotificationPreferencesInput) {
		t.Helper()
		_, _, err := validateNotificationPreferences(notificationbiz.UpdateMemberNotificationPreferencesInput{
			ExpectedRevision: 0,
			MutedKinds:       []string{},
			MutedProjectIDs:  []string{},
			Email:            email,
		})
		if !errs.HasCode(err, "invalid_notification_preferences") {
			t.Errorf("%s: got %v, want invalid_notification_preferences", name, err)
		}
	}
	checkInvalid("bad mode", &notificationbiz.EmailNotificationPreferencesInput{Mode: "weekly"})
	checkInvalid("empty mode", &notificationbiz.EmailNotificationPreferencesInput{Mode: ""})
	checkInvalid("bad kind", &notificationbiz.EmailNotificationPreferencesInput{Mode: "instant", Kinds: []string{"unknown_kind"}})
	checkInvalid("empty tz", &notificationbiz.EmailNotificationPreferencesInput{Mode: "daily", TimeZone: strPtr("")})
	checkInvalid("local tz", &notificationbiz.EmailNotificationPreferencesInput{Mode: "daily", TimeZone: strPtr("Local")})
	checkInvalid("posix tz", &notificationbiz.EmailNotificationPreferencesInput{Mode: "daily", TimeZone: strPtr("posix/UTC")})
	checkInvalid("unknown tz", &notificationbiz.EmailNotificationPreferencesInput{Mode: "daily", TimeZone: strPtr("Mars/Olympus")})
	checkInvalid("negative hour", &notificationbiz.EmailNotificationPreferencesInput{Mode: "daily", DailyHour: intPtr(-1)})
	checkInvalid("hour 24", &notificationbiz.EmailNotificationPreferencesInput{Mode: "daily", DailyHour: intPtr(24)})

	_, validated, err := validateNotificationPreferences(notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 0,
		MutedKinds:       []string{},
		MutedProjectIDs:  []string{},
		Email: &notificationbiz.EmailNotificationPreferencesInput{
			Mode:      "daily",
			Kinds:     []string{"work_item_due", "comment_mention", "work_item_due", "comment_reply"},
			TimeZone:  strPtr(" Asia/Shanghai "),
			DailyHour: intPtr(0),
		},
	})
	if err != nil || validated == nil || !slices.Equal(validated.kinds, []string{"comment_mention", "comment_reply", "work_item_due"}) ||
		validated.timeZone == nil || *validated.timeZone != "Asia/Shanghai" || validated.dailyHour == nil || *validated.dailyHour != 0 {
		t.Fatalf("valid email preferences rejected: %+v, %v", validated, err)
	}
}

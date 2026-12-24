package notification

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func TestNormalizeMutedNotificationProjects(t *testing.T) {
	got, err := normalizeMutedNotificationProjects([]string{"proj-b", "proj-a"})
	if err != nil || !slices.Equal(got, []string{"proj-a", "proj-b"}) {
		t.Fatalf("unexpected sorted result: %v, %v", got, err)
	}
	if _, err := normalizeMutedNotificationProjects([]string{"proj-a", "proj-a"}); !errs.HasCode(err, "invalid_notification_preferences") {
		t.Fatalf("duplicate muted project accepted: %v", err)
	}
	if _, err := normalizeMutedNotificationProjects([]string{"bad id"}); !errs.HasCode(err, "invalid_notification_preferences") {
		t.Fatalf("invalid project id accepted: %v", err)
	}
	atLimit := make([]string, notificationbiz.MaxMutedNotificationProjects)
	for i := range atLimit {
		atLimit[i] = fmt.Sprintf("proj-%03d", i)
	}
	if _, err := normalizeMutedNotificationProjects(atLimit); err != nil {
		t.Fatalf("200 muted projects rejected: %v", err)
	}
	overLimit := append(slices.Clone(atLimit), "proj-200")
	if _, err := normalizeMutedNotificationProjects(overLimit); !errs.HasCode(err, "invalid_notification_preferences") {
		t.Fatalf("201 muted projects accepted: %v", err)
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

	service := NewService(platformdb.NewTxManager(db), ChannelConfig{}, ChannelCollaborators{Inbox: InboxCollaborators{
		Authorize: func(_ context.Context, tx *sql.Tx, subject authz.Subject, permission string) (authz.Context[sql.Tx], error) {
			return authz.NewTenantContext(tx, subject, subject.TenantID(), permission)
		},
	}})

	// Default read must not create a row.
	got, err := service.MemberNotificationPreferences(ctx, member)
	mustNotification(t, err)
	if got.Revision != 0 || got.Categories != notificationbiz.DefaultNotificationCategories() || len(got.MutedProjectIDs) != 0 {
		t.Fatalf("unexpected default preferences: %+v", got)
	}
	var rowCount int
	mustNotification(t, db.QueryRowContext(ctx, `SELECT count(*) FROM member_notification_preferences WHERE (tenant_id,member_id)=($1,$2)`,
		tenant, member.MemberID()).Scan(&rowCount))
	if rowCount != 0 {
		t.Fatalf("GET created a preferences row: %d", rowCount)
	}

	// Updating with non-zero revision before first save conflicts.
	cats := notificationbiz.DefaultNotificationCategories()
	_, err = service.UpdateMemberNotificationPreferences(ctx, member, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 1, Categories: cats, MutedProjectIDs: []string{},
	})
	if !errs.HasCode(err, "stale_notification_preferences_revision") {
		t.Fatalf("expected revision conflict for non-existent row, got: %v", err)
	}

	// First save succeeds at revision 1.
	cats.SpaceAccess = false
	cats.Node = false
	cats.MetricDigest = false
	saved, err := service.UpdateMemberNotificationPreferences(ctx, member, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 0, Categories: cats, MutedProjectIDs: []string{project},
	})
	mustNotification(t, err)
	if saved.Revision != 1 || saved.Categories.SpaceAccess || saved.Categories.Node || !slices.Equal(saved.MutedProjectIDs, []string{project}) {
		t.Fatalf("unexpected saved preferences: %+v", saved)
	}

	// Stale revision 0 now conflicts.
	_, err = service.UpdateMemberNotificationPreferences(ctx, member, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 0, Categories: cats, MutedProjectIDs: []string{},
	})
	if !errs.HasCode(err, "stale_notification_preferences_revision") {
		t.Fatalf("expected stale revision conflict, got: %v", err)
	}

	// Mandatory space_access_review still delivers when spaceAccess is false;
	// space_access_result, metric_digest, and node_consent_revoked are suppressed.
	execNotification(t, db, `INSERT INTO space_access_requests (tenant_id,space_id,id,applicant_member_id,status,created_at)
		VALUES ($1,$2,'req-1',$3,'pending',$4)`, tenant, space, applicant.MemberID(), time.Now().UTC())
	tx, err := db.BeginTx(ctx, nil)
	mustNotification(t, err)
	defer tx.Rollback()
	mustNotification(t, Writer().AppendSpaceAccess(ctx, tx, notificationmodel.SpaceAccessNotificationWrite{
		TenantID: tenant, SpaceID: space, RequestID: "req-1",
		Kind: notificationmodel.SpaceAccessReviewNotification, Recipients: []string{member.MemberID()}, OccurredAt: time.Now().UTC(),
	}))
	mustNotification(t, Writer().AppendSpaceAccess(ctx, tx, notificationmodel.SpaceAccessNotificationWrite{
		TenantID: tenant, SpaceID: space, RequestID: "req-1",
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
	cats = notificationbiz.DefaultNotificationCategories()
	replaced, err := service.UpdateMemberNotificationPreferences(ctx, member, notificationbiz.UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 1, Categories: cats, MutedProjectIDs: []string{},
	})
	mustNotification(t, err)
	if replaced.Revision != 2 || !replaced.Categories.SpaceAccess || len(replaced.MutedProjectIDs) != 0 {
		t.Fatalf("unexpected replaced preferences: %+v", replaced)
	}
	readBack, err := service.MemberNotificationPreferences(ctx, member)
	mustNotification(t, err)
	if readBack.Revision != 2 || readBack.Categories != cats || len(readBack.MutedProjectIDs) != 0 {
		t.Fatalf("read back mismatch: %+v", readBack)
	}
}

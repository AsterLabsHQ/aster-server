package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestMetricDigestRechecksGrantRowsAcrossRepeatableReadOnPostgres(t *testing.T) {
	db := openMetricSnapshotStorageTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	ok := func(err error) {
		t.Helper()
		requireMetricSnapshotStorageOK(t, err)
	}
	config, err := WithNotificationChannels(bytes.Repeat([]byte{9}, 32), "")
	ok(err)
	repo := New(db, config, WithTestNotificationChannelEndpointValidator(func(context.Context, string) error { return nil }))
	admin := Principal{TenantID: DemoTenantID, MemberID: DemoMemberID}
	var homeSpaceID string
	ok(db.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, DemoProjectID).Scan(&homeSpaceID))
	source, err := repo.CreateProject(ctx, admin, CreateProjectInput{SpaceID: homeSpaceID, Name: "授权撤销测试来源"})
	ok(err)
	makeChart := func(projectID, name string) MetricChartRef {
		t.Helper()
		view, err := repo.CreateView(ctx, admin, projectID, ViewInput{Name: name, Mode: "metrics", Visibility: "shared"})
		ok(err)
		chart, err := repo.CreateProjectViewMetricChart(ctx, admin, projectID, view.ID, MetricChartInput{
			Name: name, Display: MetricChartDisplay{Type: "indicator"},
			Query: PanoramaMetricQueryInput{Measures: []PanoramaMetricMeasure{{ID: "count", Operation: "count"}}},
		})
		ok(err)
		return MetricChartRef{Kind: metricChartProjectViewOwner, ProjectID: projectID, ViewID: view.ID, ChartID: chart.ID}
	}
	refs := []MetricChartRef{makeChart(DemoProjectID, "项目摘要"), makeChart(source.ID, "来源摘要")}
	app, err := repo.CreateApplication(ctx, admin, CreateApplicationInput{Name: "摘要授权执行者", Visibility: "private", Scopes: automationExecutorScopes})
	ok(err)
	installed, err := repo.InstallApplication(ctx, admin, InstallApplicationInput{ApplicationID: app.ID, Scopes: automationExecutorScopes})
	ok(err)
	installationID := installed.Installation.ID
	for _, grant := range []struct{ projectID, role string }{{DemoProjectID, "editor"}, {source.ID, "viewer"}} {
		_, err := repo.SetApplicationProjectGrant(ctx, admin, installationID, grant.projectID, grant.role)
		ok(err)
	}
	var authorizationID int64
	ok(db.QueryRowContext(ctx, `SELECT authorization_id FROM application_project_grants
		WHERE (tenant_id,project_id,installation_id)=($1,$2,$3)`, admin.TenantID, DemoProjectID, installationID).Scan(&authorizationID))
	channel, err := repo.CreateSpaceNotificationChannel(ctx, admin, homeSpaceID, CreateNotificationChannelInput{
		Name: "摘要授权测试频道", Kind: notificationChannelWebhook, EndpointURL: "https://hooks.example/digest",
	})
	ok(err)
	date := time.Now().UTC().AddDate(0, 0, 2).Truncate(24 * time.Hour)
	firstSlot := date.Add(9 * time.Hour)
	_, err = repo.PutAutomationRule(ctx, admin, DemoProjectID, "digest-grant-fence", AutomationRuleInput{
		Name: "摘要授权测试规则", InstallationID: installationID, Enabled: true,
		Trigger: AutomationTrigger{EventType: automationRecurringScheduledEvent, Schedule: &AutomationSchedule{
			Frequency: "day", Every: 1, StartDate: date.Format(time.DateOnly), LocalTime: "09:00", TimeZone: "UTC",
		}},
		Action: AutomationAction{Kind: automationSendMetricDigest, ChannelID: channel.Channel.ID, Charts: refs},
	})
	ok(err)
	queue := func(at time.Time) {
		t.Helper()
		advanced, err := repo.RunNextMetricDigestAutomation(ctx, at)
		ok(err)
		if !advanced {
			t.Fatal("expected the due metric digest")
		}
	}
	loadPrincipal := func(tx *sql.Tx) (Principal, error) {
		return loadMetricDigestChannelPrincipal(ctx, tx, admin.TenantID, DemoProjectID, homeSpaceID, installationID, admin.MemberID, authorizationID)
	}
	beginBeforeRevocation := func(projectID string) *sql.Tx {
		t.Helper()
		tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
		ok(err)
		t.Cleanup(func() { _ = tx.Rollback() })
		// Start the same MVCC snapshot that delivery establishes before it locks
		// the installation. The real grant writer commits on a second connection
		// before we acquire that lock, with no timer or race-dependent sleep.
		var role string
		ok(tx.QueryRowContext(ctx, `SELECT role FROM application_project_grants
			WHERE (tenant_id,project_id,installation_id)=($1,$2,$3)`, admin.TenantID, projectID, installationID).Scan(&role))
		ok(repo.RemoveApplicationProjectGrant(ctx, admin, installationID, projectID))
		return tx
	}
	assertSerializationRetry := func(err error) {
		t.Helper()
		var postgres *pgconn.PgError
		if !errors.As(err, &postgres) || postgres.Code != "40001" {
			t.Fatalf("the authorization fence accepted a snapshot formed before revocation: %v", err)
		}
	}

	publisher := Principal{TenantID: admin.TenantID, MemberID: "lin"}
	_, err = repo.SetProjectMember(ctx, admin, source.ID, publisher.MemberID, "viewer")
	ok(err)
	publisherStale, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	ok(err)
	defer publisherStale.Rollback()
	var priorRole string
	ok(publisherStale.QueryRowContext(ctx, `SELECT role FROM project_members
		WHERE (tenant_id,project_id,member_id)=($1,$2,$3)`, publisher.TenantID, source.ID, publisher.MemberID).Scan(&priorRole))
	ok(repo.RemoveProjectMember(ctx, admin, source.ID, publisher.MemberID))
	stalePublisherActor, err := loadMetricDigestChannelPrincipal(ctx, publisherStale, admin.TenantID, DemoProjectID, homeSpaceID,
		installationID, publisher.MemberID, authorizationID)
	ok(err)
	_, err = renderMetricDigest(ctx, publisherStale, stalePublisherActor, "摘要", refs[1:], firstSlot, "")
	assertSerializationRetry(err)
	ok(publisherStale.Rollback())

	queue(firstSlot)
	sourceStale := beginBeforeRevocation(source.ID)
	actor, err := loadPrincipal(sourceStale)
	ok(err)
	_, err = renderMetricDigest(ctx, sourceStale, actor, "摘要", refs, firstSlot, "")
	assertSerializationRetry(err)
	ok(sourceStale.Rollback())

	job, err := repo.leaseNotificationChannelDelivery(ctx)
	ok(err)
	dispatch, err := repo.prepareNotificationChannelDelivery(ctx, job)
	ok(err)
	if dispatch == nil || dispatch.content.MetricDigest == nil || len(dispatch.content.MetricDigest.Charts) != 2 {
		t.Fatalf("fresh preflight did not preserve the digest's available sections: %+v", dispatch)
	}
	visible, revoked := dispatch.content.MetricDigest.Charts[0], dispatch.content.MetricDigest.Charts[1]
	if !visible.Available || visible.Chart == nil || visible.Chart.ChartID != refs[0].ChartID ||
		revoked.Available || revoked.Chart != nil || revoked.URL != "" || len(revoked.Columns) != 0 || len(revoked.Rows) != 0 || revoked.Snapshot != nil {
		t.Fatalf("fresh preflight exposed a revoked source or lost the home chart: %+v / %+v", visible, revoked)
	}

	queue(firstSlot.AddDate(0, 0, 1))
	homeJob, err := repo.leaseNotificationChannelDelivery(ctx)
	ok(err)
	if homeJob.id == job.id {
		t.Fatal("the second occurrence did not get its own delivery lease")
	}
	homeStale := beginBeforeRevocation(DemoProjectID)
	_, err = loadPrincipal(homeStale)
	assertSerializationRetry(err)
	ok(homeStale.Rollback())
	dispatch, err = repo.prepareNotificationChannelDelivery(ctx, homeJob)
	ok(err)
	if dispatch != nil {
		t.Fatal("fresh preflight authorized dispatch after the home grant was revoked")
	}
	var status, reason string
	ok(db.QueryRowContext(ctx, `SELECT status,failure_reason FROM notification_channel_deliveries WHERE (tenant_id,id)=($1,$2)`,
		admin.TenantID, homeJob.id).Scan(&status, &reason))
	if status != "canceled" || reason != "authorization_revoked" {
		t.Fatalf("fresh preflight did not settle the unauthorized delivery: %s / %s", status, reason)
	}
}

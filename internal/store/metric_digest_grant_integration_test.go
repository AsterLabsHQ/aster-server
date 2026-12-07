package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/testworld/notificationfixture"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func TestMetricDigestRechecksGrantRowsAcrossRepeatableReadOnPostgres(t *testing.T) {
	db := openMetricSnapshotStorageTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	ok := func(err error) {
		t.Helper()
		requireMetricSnapshotStorageOK(t, err)
	}
	repo, channels := NewTestNotificationChannelStore(t, db, bytes.Repeat([]byte{9}, 32), "", func(context.Context, string) error { return nil })
	admin := Principal{TenantID: DemoTenantID, MemberID: DemoMemberID}
	var homeSpaceID string
	ok(db.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, DemoProjectID).Scan(&homeSpaceID))
	source, err := DefinitionServiceForTest(repo).CreateProject(ctx, DefinitionActorForTest(admin), CreateProjectInput{SpaceID: homeSpaceID, Name: "授权撤销测试来源"})
	ok(err)
	viewsSvc := ViewsServiceForTest(repo)
	makeChart := func(projectID, name string) MetricChartRef {
		t.Helper()
		view, err := viewsSvc.CreateView(ctx, ViewsActor(admin), projectID, ViewInput{Name: name, Mode: "metrics", Visibility: "shared"})
		ok(err)
		chart, err := viewsSvc.CreateProjectViewMetricChart(ctx, ViewsActor(admin), projectID, view.ID, MetricChartInput{
			Name: name, Display: MetricChartDisplay{Type: "indicator"},
			Query: PanoramaMetricQueryInput{Measures: []PanoramaMetricMeasure{{ID: "count", Operation: "count"}}},
		})
		ok(err)
		return MetricChartRef{Kind: metricChartProjectViewOwner, ProjectID: projectID, ViewID: view.ID, ChartID: chart.ID}
	}
	refs := []MetricChartRef{makeChart(DemoProjectID, "项目摘要"), makeChart(source.ID, "来源摘要")}
	subject, err := admin.AuthorizationSubject()
	ok(err)
	openPlatform := openplatformfixture.New(db)
	app, err := openPlatform.CreateApplication(ctx, subject, admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "摘要授权执行者", Visibility: "private", Scopes: automationExecutorScopes})
	ok(err)
	installed, err := openPlatform.InstallApplication(ctx, subject, admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: automationExecutorScopes})
	ok(err)
	installationID := installed.Installation.ID
	for _, grant := range []struct{ projectID, role string }{{DemoProjectID, "editor"}, {source.ID, "viewer"}} {
		_, err := openPlatform.SetApplicationProjectGrant(ctx, subject, admin.RequestID, installationID, grant.projectID, grant.role)
		ok(err)
	}
	var authorizationID int64
	ok(db.QueryRowContext(ctx, `SELECT authorization_id FROM application_project_grants
		WHERE (tenant_id,project_id,installation_id)=($1,$2,$3)`, admin.TenantID, DemoProjectID, installationID).Scan(&authorizationID))
	channel, err := channels.CreateSpaceNotificationChannel(ctx, subject, admin.RequestID, homeSpaceID, notificationfixture.CreateNotificationChannelInput{
		Name: "摘要授权测试频道", Kind: "webhook", EndpointURL: "https://hooks.example/digest",
	})
	ok(err)
	date := time.Now().UTC().AddDate(0, 0, 2).Truncate(24 * time.Hour)
	firstSlot := date.Add(9 * time.Hour)
	_, err = AutomationServiceForTest(repo).PutAutomationRule(ctx, AutomationActorForTest(admin), DemoProjectID, "digest-grant-fence", AutomationRuleInput{
		Name: "摘要授权测试规则", InstallationID: installationID, Enabled: true,
		Trigger: AutomationTrigger{EventType: automationRecurringScheduledEvent, Schedule: &AutomationSchedule{
			Frequency: "day", Every: 1, StartDate: date.Format(time.DateOnly), LocalTime: "09:00", TimeZone: "UTC",
		}},
		Action: AutomationAction{Kind: automationSendMetricDigest, ChannelID: channel.Channel.ID, Charts: refs},
	})
	ok(err)
	queue := func(at time.Time) {
		t.Helper()
		advanced, err := AutomationServiceForTest(repo).RunNextMetricDigestAutomation(ctx, at)
		ok(err)
		if !advanced {
			t.Fatal("expected the due metric digest")
		}
	}
	loadAuthority := func(tx *sql.Tx) (metricDigestChannelAuthority, error) {
		return loadMetricDigestChannelAuthority(ctx, tx, admin.TenantID, DemoProjectID, homeSpaceID,
			installationID, admin.MemberID, authorizationID, refs)
	}
	t.Run("proof cannot move to another transaction, project, board, or chart", func(t *testing.T) {
		tx, err := db.BeginTx(ctx, nil)
		ok(err)
		defer tx.Rollback()
		other, err := db.BeginTx(ctx, nil)
		ok(err)
		defer other.Rollback()
		authority, err := loadMetricDigestChannelAuthority(ctx, tx, admin.TenantID, DemoProjectID, homeSpaceID,
			installationID, admin.MemberID, authorizationID, refs[:1])
		ok(err)
		read := &metricDigestChartRead{installation: authority.installation, spaceID: homeSpaceID, ref: refs[0], projects: []string{DemoProjectID}}
		readContext := context.WithValue(ctx, metricDigestChartReadKey{}, read)
		actor := authority.installation.principal()
		ok(appInstallationAccess(readContext, tx, actor, ApplicationScopeWorkItemsRead, false))
		_, err = applicationProjectRevision(readContext, tx, actor, DemoProjectID, ApplicationScopeWorkItemsRead, false)
		ok(err)
		assertCode := func(err error, want string) {
			t.Helper()
			if got := automationDomainCode(err); got != want {
				t.Fatalf("authority error = %q (%v), want %q", got, err, want)
			}
		}
		assertCode(appInstallationAccess(ctx, tx, actor, ApplicationScopeWorkItemsRead, false), "invalid_token")
		assertCode(appInstallationAccess(readContext, other, actor, ApplicationScopeWorkItemsRead, false), "automation_authority_unavailable")
		assertCode(appInstallationAccess(readContext, tx, actor, ApplicationScopeWorkItemsRead, true), "automation_authority_unavailable")
		assertCode(appInstallationAccess(readContext, tx, actor, ApplicationScopeWorkItemsWrite, false), "automation_authority_unavailable")
		assertCode(appInstallationAccess(readContext, tx, admin, ApplicationScopeWorkItemsRead, false), "automation_authority_unavailable")
		withToken := actor
		withToken.appTokenDigest[0] = 1
		assertCode(appInstallationAccess(readContext, tx, withToken, ApplicationScopeWorkItemsRead, false), "automation_authority_unavailable")
		_, err = applicationProjectRevision(readContext, tx, actor, source.ID, ApplicationScopeWorkItemsRead, false)
		assertCode(err, "project_not_found")
		_, err = read.findSpaceBoard(readContext, tx, actor, refs[0].ViewID, homeSpaceID)
		assertCode(err, "metric_board_not_found")
		_, err = authority.publisher.resolveChart(ctx, other, refs[0])
		assertCode(err, "automation_authority_unavailable")
		_, err = authority.readChart(ctx, tx, refs[1])
		assertCode(err, "automation_authority_unavailable")
		chart, err := authority.publisher.resolveChart(ctx, tx, refs[0])
		ok(err)
		audience, err := authz.NewProjectPublicAudience(admin.TenantID, []string{source.ID})
		ok(err)
		_, err = readPublicMetricDigestChart(ctx, tx, admin.TenantID, chart, audience)
		assertCode(err, "metric_snapshot_requires_public_query")
	})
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
		ok(openPlatform.RemoveApplicationProjectGrant(ctx, subject, admin.RequestID, installationID, projectID))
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
	definitions := DefinitionServiceForTest(repo)
	_, err = definitions.SetProjectMember(ctx, DefinitionActorForTest(admin), source.ID, publisher.MemberID, "viewer")
	ok(err)
	publisherStale, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	ok(err)
	defer publisherStale.Rollback()
	var priorRole string
	ok(publisherStale.QueryRowContext(ctx, `SELECT role FROM project_members
		WHERE (tenant_id,project_id,member_id)=($1,$2,$3)`, publisher.TenantID, source.ID, publisher.MemberID).Scan(&priorRole))
	ok(definitions.RemoveProjectMember(ctx, DefinitionActorForTest(admin), source.ID, publisher.MemberID))
	stalePublisherAuthority, err := loadMetricDigestChannelAuthority(ctx, publisherStale, admin.TenantID, DemoProjectID, homeSpaceID,
		installationID, publisher.MemberID, authorizationID, refs[1:])
	ok(err)
	_, err = stalePublisherAuthority.readChart(ctx, publisherStale, refs[1])
	assertSerializationRetry(err)
	ok(publisherStale.Rollback())

	queue(firstSlot)
	sourceStale := beginBeforeRevocation(source.ID)
	authority, err := loadAuthority(sourceStale)
	ok(err)
	_, err = authority.readChart(ctx, sourceStale, refs[1])
	assertSerializationRetry(err)
	ok(sourceStale.Rollback())

	var content notificationfixture.NotificationContent
	var firstDeliveryID string
	advanced, err := channels.RunNextNotificationChannelDelivery(ctx, notificationfixture.SenderFunc(
		func(_ context.Context, _, _ string, _ []byte, deliveryID string, payload notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult {
			firstDeliveryID, content = deliveryID, payload
			return openplatformfixture.WebhookDeliveryResult{StatusCode: http.StatusNoContent}
		}))
	ok(err)
	if !advanced || content.MetricDigest == nil || len(content.MetricDigest.Charts) != 2 {
		t.Fatalf("fresh preflight did not preserve the digest's available sections: %+v", content)
	}
	visible, revoked := content.MetricDigest.Charts[0], content.MetricDigest.Charts[1]
	if !visible.Available || visible.Chart == nil || visible.Chart.ChartID != refs[0].ChartID ||
		revoked.Available || revoked.Chart != nil || revoked.URL != "" || len(revoked.Columns) != 0 || len(revoked.Rows) != 0 || revoked.Snapshot != nil {
		t.Fatalf("fresh preflight exposed a revoked source or lost the home chart: %+v / %+v", visible, revoked)
	}

	queue(firstSlot.AddDate(0, 0, 1))
	var homeDeliveryID string
	ok(db.QueryRowContext(ctx, `SELECT id FROM notification_channel_deliveries
		WHERE (tenant_id,project_id)=($1,$2) AND status='pending'`, admin.TenantID, DemoProjectID).Scan(&homeDeliveryID))
	if homeDeliveryID == firstDeliveryID {
		t.Fatal("the second occurrence did not get its own delivery")
	}
	homeStale := beginBeforeRevocation(DemoProjectID)
	_, err = loadAuthority(homeStale)
	assertSerializationRetry(err)
	ok(homeStale.Rollback())
	advanced, err = channels.RunNextNotificationChannelDelivery(ctx, notificationfixture.SenderFunc(
		func(context.Context, string, string, []byte, string, notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult {
			t.Fatal("fresh preflight authorized dispatch after the home grant was revoked")
			return openplatformfixture.WebhookDeliveryResult{}
		}))
	ok(err)
	if !advanced {
		t.Fatal("worker did not process the unauthorized delivery")
	}
	var status, reason string
	ok(db.QueryRowContext(ctx, `SELECT status,failure_reason FROM notification_channel_deliveries WHERE (tenant_id,id)=($1,$2)`,
		admin.TenantID, homeDeliveryID).Scan(&status, &reason))
	if status != "canceled" || reason != "authorization_revoked" {
		t.Fatalf("fresh preflight did not settle the unauthorized delivery: %s / %s", status, reason)
	}
}

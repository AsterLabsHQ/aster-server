package server_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	querymetrics "github.com/AsterLabsHQ/aster-server/internal/data/query/metrics"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/datafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestMetricDigestRechecksGrantRowsAcrossRepeatableReadOnPostgres(t *testing.T) {
	db := pgfixture.Open(t, t.Context())
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	ok := func(err error) {
		t.Helper()
		must(t, err)
	}
	ok(schema.SeedDemo(ctx, db))
	workItems := newWorkItemTestService(db)
	channels := metricDigestTestChannels(t, db, 9, "", workItems.Pipeline())
	definitions := newDefinitionTestService(db, newIdentityTestService(db))
	automations := datafixture.NewAutomationService(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	adminDef := definitionActorForAPITest(t, admin)
	adminViews := viewsActorForAPITest(t, admin)
	var homeSpaceID string
	ok(db.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, schema.DemoProjectID).Scan(&homeSpaceID))
	source, err := definitions.CreateProject(ctx, adminDef, configmodel.CreateProjectInput{SpaceID: homeSpaceID, Name: "授权撤销测试来源"})
	ok(err)
	viewsSvc := newViewsTestService(db)
	makeChart := func(projectID, name string) viewsmodel.MetricChartRef {
		t.Helper()
		view, err := viewsSvc.CreateView(ctx, adminViews, projectID, viewsmodel.ViewInput{Name: name, Mode: "metrics", Visibility: "shared"})
		ok(err)
		chart, err := viewsSvc.CreateProjectViewMetricChart(ctx, adminViews, projectID, view.ID, viewsmodel.MetricChartInput{
			Name: name, Display: viewsmodel.MetricChartDisplay{Type: "indicator"},
			Query: viewsmodel.PanoramaMetricQueryInput{Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}},
		})
		ok(err)
		return viewsmodel.MetricChartRef{Kind: "project_view", ProjectID: projectID, ViewID: view.ID, ChartID: chart.ID}
	}
	refs := []viewsmodel.MetricChartRef{makeChart(schema.DemoProjectID, "项目摘要"), makeChart(source.ID, "来源摘要")}
	subject, err := admin.AuthorizationSubject()
	ok(err)
	openPlatform := openplatformfixture.New(db)
	app, err := openPlatform.CreateApplication(ctx, subject, admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "摘要授权执行者", Visibility: "private", Scopes: automationmodel.ExecutorScopes()})
	ok(err)
	installed, err := openPlatform.InstallApplication(ctx, subject, admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: automationmodel.ExecutorScopes()})
	ok(err)
	installationID := installed.Installation.ID
	for _, grant := range []struct{ projectID, role string }{{schema.DemoProjectID, "editor"}, {source.ID, "viewer"}} {
		_, err := openPlatform.PutApplicationProjectGrant(ctx, subject, admin.RequestID, installationID, grant.projectID, openplatformbiz.SetApplicationProjectGrantInput{Role: grant.role, AutomationAssign: false})
		ok(err)
	}
	var authorizationID int64
	ok(db.QueryRowContext(ctx, `SELECT authorization_id FROM application_project_grants
		WHERE (tenant_id,project_id,installation_id)=($1,$2,$3)`, admin.TenantID, schema.DemoProjectID, installationID).Scan(&authorizationID))
	channel, err := channels.CreateSpaceNotificationChannel(ctx, subject, admin.RequestID, homeSpaceID, notificationfixture.CreateNotificationChannelInput{
		Name: "摘要授权测试频道", Kind: "webhook", EndpointURL: "https://hooks.example/digest",
	})
	ok(err)
	date := time.Now().UTC().AddDate(0, 0, 2).Truncate(24 * time.Hour)
	firstSlot := date.Add(9 * time.Hour)
	_, err = automations.PutAutomationRule(ctx, metricDigestAutomationActor(t, admin), schema.DemoProjectID, "digest-grant-fence", automationmodel.AutomationRuleInput{
		Name: "摘要授权测试规则", InstallationID: installationID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "automation.recurring_scheduled", Schedule: &automationmodel.AutomationSchedule{
			Frequency: "day", Every: 1, StartDate: date.Format(time.DateOnly), LocalTime: "09:00", TimeZone: "UTC",
		}},
		Actions: []automationmodel.AutomationAction{{Kind: "send_metric_digest", ChannelID: channel.Channel.ID, Charts: refs}},
	})
	ok(err)
	queue := func(at time.Time) {
		t.Helper()
		advanced, err := automations.RunNextMetricDigestAutomation(ctx, at)
		ok(err)
		if !advanced {
			t.Fatal("expected the due metric digest")
		}
	}
	renderer := querymetrics.NotificationDigestRenderer{}
	loadAuthority := func(tx *sql.Tx, projectID, publisherID string, grant int64, charts []viewsmodel.MetricChartRef) (func(string) (notificationmodel.Content, error), error) {
		raw, err := json.Marshal(automationmodel.AutomationAction{Charts: charts})
		if err != nil {
			return nil, err
		}
		return renderer.LoadChannelTx(ctx, tx, notificationtx.MetricDigestRequest{
			TenantID: admin.TenantID, ProjectID: projectID, SpaceID: homeSpaceID,
			InstallationID: installationID, PublisherID: publisherID, AuthorizationID: grant,
			Action: raw, ScheduledFor: sql.NullTime{Time: firstSlot, Valid: true},
		})
	}
	t.Run("digest is bound to the saved grant, chart list, and transaction", func(t *testing.T) {
		tx, err := db.BeginTx(ctx, nil)
		ok(err)
		defer tx.Rollback()
		_, err = loadAuthority(tx, source.ID, admin.MemberID, authorizationID, refs)
		requireMetricSnapshotError(t, err, http.StatusForbidden, "automation_authority_unavailable")
		_, err = loadAuthority(tx, schema.DemoProjectID, admin.MemberID, authorizationID+1, refs)
		requireMetricSnapshotError(t, err, http.StatusForbidden, "automation_authority_unavailable")
		render, err := loadAuthority(tx, schema.DemoProjectID, admin.MemberID, authorizationID, refs[:1])
		ok(err)
		content, err := render("https://aster.example")
		ok(err)
		if content.MetricDigest == nil || len(content.MetricDigest.Charts) != 1 || content.MetricDigest.Charts[0].Chart == nil || *content.MetricDigest.Charts[0].Chart != refs[0] {
			t.Fatalf("rendered charts beyond the bound delivery: %+v", content)
		}
		ok(tx.Rollback())
		if _, err := render("https://aster.example"); !errors.Is(err, sql.ErrTxDone) {
			t.Fatalf("bound renderer outlived the grant transaction: %v", err)
		}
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

	publisher := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	_, err = definitions.SetProjectMember(ctx, adminDef, source.ID, publisher.MemberID, "viewer")
	ok(err)
	publisherStale, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	ok(err)
	defer publisherStale.Rollback()
	var priorRole string
	ok(publisherStale.QueryRowContext(ctx, `SELECT role FROM project_members
		WHERE (tenant_id,project_id,member_id)=($1,$2,$3)`, publisher.TenantID, source.ID, publisher.MemberID).Scan(&priorRole))
	ok(definitions.RemoveProjectMember(ctx, adminDef, source.ID, publisher.MemberID))
	stalePublisherAuthority, err := loadAuthority(publisherStale, schema.DemoProjectID, publisher.MemberID, authorizationID, refs[1:])
	ok(err)
	_, err = stalePublisherAuthority("")
	assertSerializationRetry(err)
	ok(publisherStale.Rollback())

	queue(firstSlot)
	sourceStale := beginBeforeRevocation(source.ID)
	authority, err := loadAuthority(sourceStale, schema.DemoProjectID, admin.MemberID, authorizationID, refs[1:])
	ok(err)
	_, err = authority("")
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
		WHERE (tenant_id,project_id)=($1,$2) AND status='pending'`, admin.TenantID, schema.DemoProjectID).Scan(&homeDeliveryID))
	if homeDeliveryID == firstDeliveryID {
		t.Fatal("the second occurrence did not get its own delivery")
	}
	homeStale := beginBeforeRevocation(schema.DemoProjectID)
	_, err = loadAuthority(homeStale, schema.DemoProjectID, admin.MemberID, authorizationID, refs)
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

package notification

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	webhookbiz "github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/internal/data/webhook"
)

func TestNotificationChannelTenantIsolationAndTimeoutCircuitOnPostgres(t *testing.T) {
	db := openNotificationTestDB(t)
	ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
	defer stop()
	const (
		slowTenant   = "slow-channel-tenant"
		fastTenant   = "z-fast-channel-tenant"
		slowEndpoint = "https://slow.example/hooks/slow"
		fastEndpoint = "https://fast.example/hooks/fast"
	)
	config, err := NewChannelConfig(bytes.Repeat([]byte{4}, 32), "https://workspace.example/{projectId}/{workItemId}")
	mustNotification(t, err)
	config = config.WithEndpointValidator(func(context.Context, string) error { return nil })
	collaborators := ChannelCollaborators{
		AuthorizeSpace: func(_ context.Context, tx *sql.Tx, subject authz.Subject, spaceID string, _ bool) (authz.Context[sql.Tx], error) {
			return authz.NewSpaceContext(tx, subject, subject.TenantID(), spaceID, "notification_channel.manage")
		},
		AppendAudit: func(context.Context, *sql.Tx, authz.Subject, string, notificationbiz.NotificationChannel, string, bool) error {
			return nil
		},
		LoadMetricDigest: func(_ context.Context, _ *sql.Tx, request MetricDigestRequest) (func(string) (notificationbiz.NotificationContent, error), error) {
			return func(string) (notificationbiz.NotificationContent, error) {
				return notificationbiz.NotificationContent{Title: request.Title}, nil
			}, nil
		},
	}
	service := NewService(platformdb.NewTxManager(db), config, collaborators)
	replica := NewService(platformdb.NewTxManager(db), config, collaborators)
	slow := seedFairChannel(t, ctx, db, service, slowTenant, slowEndpoint, true)
	seedFairChannel(t, ctx, db, service, fastTenant, fastEndpoint, false)

	assertDue := func(id string, due time.Time) {
		t.Helper()
		var valid bool
		mustNotification(t, db.QueryRowContext(ctx, `SELECT next_attempt_at IS NULL
			AND last_due_at IS NOT DISTINCT FROM $3::timestamptz AND last_due_at < last_attempt_at
			AND lease_expires_at=last_attempt_at+$4::integer*interval '1 second'
			FROM notification_channel_deliveries WHERE (tenant_id,id)=($1,$2) AND status='leased'`,
			slowTenant, id, due, int(webhook.DeliveryLeaseDuration/time.Second)).Scan(&valid))
		if !valid {
			t.Fatalf("channel delivery %s lost its due time or claim time", id)
		}
	}
	var initialDue time.Time
	mustNotification(t, db.QueryRowContext(ctx, `UPDATE notification_channel_deliveries
		SET next_attempt_at=statement_timestamp()-interval '5 minutes'
		WHERE tenant_id=$1 AND run_id='run' AND status='pending' RETURNING next_attempt_at`, slowTenant).Scan(&initialDue))
	attempt, cancelAttempt := context.WithCancel(ctx)
	defer cancelAttempt()
	started := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		_, err := service.RunNextNotificationChannelDelivery(attempt, channelIntegrationSender(func(send context.Context,
			_, endpoint string, _ []byte, id string, _ notificationbiz.NotificationContent,
		) webhookbiz.DeliveryResult {
			if endpoint != slowEndpoint {
				t.Errorf("first sender targeted %s, want slow tenant", endpoint)
			}
			started <- id
			<-send.Done()
			return webhookbiz.DeliveryResult{FailureReason: "timeout"}
		}))
		done <- err
	}()
	var headID string
	select {
	case headID = <-started:
	case err := <-done:
		t.Fatalf("slow sender never started: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	assertDue(headID, initialDue)

	worked, err := replica.RunNextNotificationChannelDelivery(ctx, channelIntegrationSender(func(_ context.Context,
		_ string, endpoint string, _ []byte, _ string, _ notificationbiz.NotificationContent,
	) webhookbiz.DeliveryResult {
		if endpoint != fastEndpoint {
			t.Errorf("second replica claimed %s while slow route was leased", endpoint)
		}
		return webhookbiz.DeliveryResult{StatusCode: http.StatusNoContent}
	}))
	mustNotification(t, err)
	if !worked {
		t.Fatal("slow channel blocked a different tenant")
	}
	if _, err := replica.leaseNotificationChannelDelivery(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected one in-flight delivery on the slow route, got %v", err)
	}
	cancelAttempt()
	mustNotification(t, <-done)

	routeKey := notificationChannelRouteKey("space", slow.ID)
	var retryDue time.Time
	for attempt := 1; attempt <= 3; attempt++ {
		var timeouts, attempts int
		var status string
		var blocked bool
		mustNotification(t, db.QueryRowContext(ctx, `SELECT d.status,d.attempt_count,s.consecutive_timeouts,
			COALESCE(s.blocked_until > clock_timestamp(),false)
			FROM notification_channel_deliveries d JOIN job_delivery_scopes s ON s.tenant_id=d.tenant_id
			WHERE (d.tenant_id,d.id,s.queue_kind,s.route_key)=($1,$2,$3,$4)`,
			slowTenant, headID, jobs.NotificationChannelDeliveryQueue, routeKey).Scan(&status, &attempts, &timeouts, &blocked))
		if status != "retrying" || attempts != attempt || timeouts != attempt || blocked != (attempt == 3) {
			t.Fatalf("timeout %d state: %s, attempts=%d timeouts=%d blocked=%t", attempt, status, attempts, timeouts, blocked)
		}
		mustNotification(t, db.QueryRowContext(ctx, `UPDATE notification_channel_deliveries SET next_attempt_at=clock_timestamp()-interval '1 day'
			WHERE (tenant_id,id)=($1,$2) RETURNING next_attempt_at`, slowTenant, headID).Scan(&retryDue))
		if attempt == 3 {
			break
		}
		worked, err := replica.RunNextNotificationChannelDelivery(ctx, channelIntegrationSender(func(_ context.Context,
			_, endpoint string, _ []byte, id string, _ notificationbiz.NotificationContent,
		) webhookbiz.DeliveryResult {
			if endpoint != slowEndpoint || id != headID {
				t.Errorf("timeout retry sent wrong delivery %s to %s", id, endpoint)
			}
			return webhookbiz.DeliveryResult{FailureReason: "timeout"}
		}))
		mustNotification(t, err)
		if !worked {
			t.Fatal("eligible timeout retry was not leased")
		}
	}
	if _, err := service.leaseNotificationChannelDelivery(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("circuit did not park all jobs on the slow route: %v", err)
	}
	execNotification(t, db, `UPDATE job_delivery_scopes SET blocked_until=clock_timestamp()-interval '1 second'
		WHERE (queue_kind,tenant_id,route_key)=($1,$2,$3)`, jobs.NotificationChannelDeliveryQueue, slowTenant, routeKey)
	probe, err := replica.leaseNotificationChannelDelivery(ctx)
	mustNotification(t, err)
	if probe.id != headID || probe.attemptCount != 4 {
		t.Fatalf("first recovery probe did not retain delivery identity: %+v", probe)
	}
	assertDue(probe.id, retryDue)
	if _, err := service.leaseNotificationChannelDelivery(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("second half-open probe was admitted: %v", err)
	}
	mustNotification(t, replica.settleNotificationChannelDelivery(ctx, probe, webhookbiz.DeliveryResult{StatusCode: http.StatusNoContent}, true))
	var tailDue time.Time
	mustNotification(t, db.QueryRowContext(ctx, `SELECT next_attempt_at FROM notification_channel_deliveries
		WHERE tenant_id=$1 AND run_id='run-tail' AND status='pending'`, slowTenant).Scan(&tailDue))
	tail, err := service.leaseNotificationChannelDelivery(ctx)
	mustNotification(t, err)
	if tail.id == headID || tail.tenantID != slowTenant {
		t.Fatalf("route did not resume following an acknowledged probe: %+v", tail)
	}
	assertDue(tail.id, tailDue)
	for attempt := 2; attempt <= 3; attempt++ {
		execNotification(t, db, `UPDATE notification_channel_deliveries SET lease_expires_at=clock_timestamp()-interval '1 second'
			WHERE (tenant_id,id)=($1,$2)`, slowTenant, tail.id)
		next, err := replica.leaseNotificationChannelDelivery(ctx)
		mustNotification(t, err)
		if next.id != tail.id || next.token == tail.token || next.attemptCount != attempt {
			t.Fatalf("worker restart did not fence repeated claim %d: %+v", attempt, next)
		}
		assertDue(next.id, tailDue)
		mustNotification(t, service.settleNotificationChannelDelivery(ctx, tail, webhookbiz.DeliveryResult{StatusCode: http.StatusNoContent}, true))
		var live bool
		mustNotification(t, db.QueryRowContext(ctx, `SELECT status='leased' AND lease_token=$3::uuid
			FROM notification_channel_deliveries WHERE (tenant_id,id)=($1,$2)`, slowTenant, next.id, next.token).Scan(&live))
		if !live {
			t.Fatalf("stale worker overwrote recovered lease %d", attempt)
		}
		tail = next
	}
}

func seedFairChannel(t *testing.T, ctx context.Context, db *sql.DB, service *Service, tenant, endpoint string, extra bool) notificationbiz.NotificationChannel {
	t.Helper()
	const space, project = "space", "project"
	execNotification(t, db, `INSERT INTO tenants (id,slug,name) VALUES ($1,$1,$1)`, tenant)
	admin := seedNotificationMember(t, db, tenant, "owner")
	execNotification(t, db, `INSERT INTO spaces (tenant_id,id,name) VALUES ($1,$2,$2)`, tenant, space)
	execNotification(t, db, `INSERT INTO projects (tenant_id,id,name,space_id) VALUES ($1,$2,$2,$3)`, tenant, project, space)
	execNotification(t, db, `INSERT INTO space_members (tenant_id,space_id,member_id,role)
		VALUES ($1,$2,$3,'admin')`, tenant, space, admin.MemberID())
	created, err := service.CreateSpaceNotificationChannel(ctx, admin, "create-channel-"+tenant, space, notificationbiz.CreateNotificationChannelInput{
		Name: "delivery fixture", Kind: "feishu_bot", EndpointURL: endpoint, SigningSecret: "fixture signing value",
	})
	mustNotification(t, err)
	seedNotificationChannelRun(t, db, tenant, project, admin.MemberID())
	if extra {
		execNotification(t, db, `INSERT INTO automation_runs
			(tenant_id,project_id,id,rule_id,rule_revision,trigger_position,status,scheduled_for,occurrence_date,schedule_generation)
			VALUES ($1,$2,'run-tail','rule',1,2,'succeeded',clock_timestamp()+interval '1 day',current_date+1,1)`, tenant, project)
	}
	mustNotification(t, platformdb.NewTxManager(db).ReadWrite(ctx, func(tx *sql.Tx) error {
		channel := created.Channel
		delivery := ChannelDelivery{TenantID: tenant, ProjectID: project, RunID: "run", SpaceID: space,
			ChannelID: channel.ID, ChannelKind: channel.Kind, Generation: 1}
		if err := EnqueueChannelDeliveryTx(ctx, tx, delivery); err != nil || !extra {
			return err
		}
		delivery.RunID = "run-tail"
		return EnqueueChannelDeliveryTx(ctx, tx, delivery)
	}))
	return created.Channel
}

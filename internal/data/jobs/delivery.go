package jobs

import (
	"context"
	"database/sql"
	"time"

	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

type DeliveryQueue string

const (
	WebhookDeliveryQueue             DeliveryQueue = "webhook_delivery"
	NotificationChannelDeliveryQueue DeliveryQueue = "notification_channel_delivery"

	DeliveryTenantLimit  = 2
	deliveryTimeoutLimit = 3
	deliveryCooldown     = time.Minute
)

// TryLockDeliveryTenantTx fences route selection and in-flight admission for
// a single tenant across worker replicas.
func TryLockDeliveryTenantTx(ctx context.Context, tx *sql.Tx, queue DeliveryQueue, tenantID string) (bool, error) {
	var locked bool
	err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended(
		jsonb_build_array('job_delivery_tenant',$1::text,$2::text)::text,0))`, string(queue), tenantID).Scan(&locked)
	return locked, err
}

// TouchDeliveryScopeTx advances the tenant, then route, fairness positions.
func TouchDeliveryScopeTx(ctx context.Context, tx *sql.Tx, queue DeliveryQueue, tenantID, routeKey string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO job_delivery_scopes
		(queue_kind,tenant_id,route_key,last_claimed_at) VALUES ($1,$2,'',clock_timestamp()),($1,$2,$3,clock_timestamp())
		ON CONFLICT (queue_kind,tenant_id,route_key) DO UPDATE SET last_claimed_at = EXCLUDED.last_claimed_at`,
		string(queue), tenantID, routeKey)
	return err
}

// RecordDeliveryOutcomeTx changes only the route whose matching lease
// settled. Authorization failures are handled separately from transport outcomes.
func RecordDeliveryOutcomeTx(ctx context.Context, tx *sql.Tx, queue DeliveryQueue, tenantID, routeKey string, timedOut bool) error {
	var opened bool
	err := tx.QueryRowContext(ctx, `INSERT INTO job_delivery_scopes AS scope
		(queue_kind,tenant_id,route_key,consecutive_timeouts) VALUES ($1,$2,$3,CASE WHEN $4 THEN 1 ELSE 0 END)
		ON CONFLICT (queue_kind,tenant_id,route_key) DO UPDATE
		SET consecutive_timeouts=CASE WHEN $4 THEN LEAST(scope.consecutive_timeouts+1,$5) ELSE 0 END,
			blocked_until=CASE WHEN $4 AND scope.consecutive_timeouts+1 >= $5
				THEN clock_timestamp()+$6::integer * interval '1 second' END
		RETURNING blocked_until IS NOT NULL`, string(queue), tenantID, routeKey, timedOut,
		deliveryTimeoutLimit, int(deliveryCooldown/time.Second)).Scan(&opened)
	if err == nil && opened {
		telemetry.RecordWorkerRetry(ctx, string(queue), "circuit_open")
	}
	return err
}

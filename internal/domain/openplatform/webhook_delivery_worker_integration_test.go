package openplatform_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"ones.local/backend/internal/webhook"
)

func TestWebhookClaimSettlesOnlySelectedDueCandidatesOnPostgres(t *testing.T) {
	f := newEventTestFixture(t)
	sub := f.subscribe(t, "https://events.example.test/hooks")
	const (
		expiredID = "worker-expired"
		revokedID = "worker-expired-and-withdrawn"
		readyID   = "worker-ready"
		tailID    = "worker-withdrawn-after-ready"
	)
	for _, eventID := range []string{expiredID, revokedID, readyID, tailID} {
		f.publish(t, eventID, true, time.Now().UTC())
	}
	for _, eventID := range []string{expiredID, revokedID} {
		job, err := f.service.LeaseWebhookDelivery(f.ctx)
		mustOpenPlatform(t, err)
		if job == nil || job.Event.ID != eventID || job.Attempt != 1 {
			t.Fatalf("expected initial attempt for %s, got %+v", eventID, job)
		}
	}
	execOpenPlatform(t, f.ctx, f.db, `UPDATE event_webhook_deliveries
		SET lease_expires_at = statement_timestamp()-interval '10 seconds', deadline_at = statement_timestamp()-interval '1 second'
		WHERE (tenant_id, subscription_id) = ($1, $2) AND event_id = ANY($3::text[])`,
		f.owner.TenantID(), sub.ID, []string{expiredID, revokedID})
	execOpenPlatform(t, f.ctx, f.db, `UPDATE event_outbox SET customer_visible = false
		WHERE (tenant_id, project_id) = ($1, $2) AND event_id = ANY($3::text[])`,
		f.owner.TenantID(), f.project, []string{revokedID, tailID})

	job, err := f.service.LeaseWebhookDelivery(f.ctx)
	mustOpenPlatform(t, err)
	if job == nil || job.Event.ID != readyID || job.Attempt != 1 {
		t.Fatalf("ready job was blocked by terminal candidates: %+v", job)
	}

	assertState := func(eventID, status, reason string, attempts int, finished bool) {
		t.Helper()
		var gotStatus, gotReason string
		var gotAttempts int
		var gotFinished, clearedLease bool
		mustOpenPlatform(t, f.db.QueryRowContext(f.ctx, `SELECT status, failure_reason, attempt_count,
			finished_at IS NOT NULL, lease_token IS NULL AND lease_expires_at IS NULL
			FROM event_webhook_deliveries WHERE (tenant_id, subscription_id, event_id) = ($1, $2, $3)`,
			f.owner.TenantID(), sub.ID, eventID).Scan(&gotStatus, &gotReason, &gotAttempts, &gotFinished, &clearedLease))
		if gotStatus != status || gotReason != reason || gotAttempts != attempts || gotFinished != finished || !clearedLease {
			t.Fatalf("%s settled to %s / %s with %d attempts, finished=%t, cleared lease=%t",
				eventID, gotStatus, gotReason, gotAttempts, gotFinished, clearedLease)
		}
	}
	assertState(expiredID, "failed", "retry_window_exhausted", 1, true)
	assertState(revokedID, "canceled", "authorization_revoked", 1, true)
	// A later invalid row has not been visited merely because an earlier row was leased.
	assertState(tailID, "pending", "", 0, false)

	mustOpenPlatform(t, f.service.FinishWebhookDelivery(f.ctx, *job, webhook.DeliveryResult{StatusCode: http.StatusNoContent}))
	sender := fixtureWebhookSender(func(context.Context, string, string, []byte, []byte) (int, time.Duration, error) {
		t.Error("withdrawn event reached the sender")
		return http.StatusNoContent, 0, nil
	})
	worked, err := f.service.DeliverNextWebhook(f.ctx, sender, nil)
	mustOpenPlatform(t, err)
	if !worked {
		t.Fatal("terminalizing an invalid candidate did not count as queue progress")
	}
	assertState(readyID, "delivered", "", 1, true)
	assertState(tailID, "canceled", "authorization_revoked", 0, true)
	worked, err = f.service.DeliverNextWebhook(f.ctx, sender, nil)
	mustOpenPlatform(t, err)
	if worked {
		t.Fatal("empty poll reported queue progress")
	}
}

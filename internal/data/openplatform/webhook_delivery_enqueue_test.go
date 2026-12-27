package openplatform_test

import (
	"testing"
	"time"
)

func TestWebhookRequiresSealedSourceOnPostgres(t *testing.T) {
	f := newEventTestFixture(t)
	sub := f.subscribe(t, "https://events.example.test/hooks")
	for _, id := range []string{"no-copy", "queued"} {
		f.publish(t, id, true, time.Now().UTC())
	}
	execOpenPlatform(t, f.ctx, f.db, `UPDATE event_outbox SET customer_payload=NULL WHERE event_id='no-copy'`)
	mustOpenPlatform(t, f.service.EnqueueWebhookDeliveries(f.ctx))
	var count int
	var same bool
	mustOpenPlatform(t, f.db.QueryRowContext(f.ctx, `SELECT count(*),bool_and(d.event_id='queued' AND d.payload=o.customer_payload)
        FROM event_webhook_deliveries d JOIN event_outbox o USING(tenant_id,event_id)
        WHERE d.subscription_id=$1`, sub.ID).Scan(&count, &same))
	if count != 1 || !same {
		t.Fatal("queue did not retain only the bound snapshot")
	}
	job, err := f.service.LeaseWebhookDelivery(f.ctx)
	mustOpenPlatform(t, err)
	if job == nil || job.Event.ID != "queued" {
		t.Fatal("missing delivery")
	}
	execOpenPlatform(t, f.ctx, f.db, `UPDATE event_outbox SET customer_payload=NULL WHERE event_id='queued'`)
	ok, err := f.service.CheckWebhookDelivery(f.ctx, *job)
	mustOpenPlatform(t, err)
	if ok {
		t.Fatal("a leased copy survived the loss of its source snapshot")
	}
}

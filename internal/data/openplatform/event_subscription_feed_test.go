package openplatform_test

import (
	"testing"
	"time"

	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
)

func TestFeedRequiresBoundSnapshotOnPostgres(t *testing.T) {
	f := newEventTestFixture(t)
	sub := f.subscribe(t, "")
	for _, id := range []string{"missing", "wrong-project", "wrong-name", "wrong-id", "visible", "tail"} {
		f.publish(t, id, true, time.Now().UTC())
	}
	// Leave the private envelopes intact. Even an expired private event must
	// have no effect on expiry, the returned cursor, or hasMore.
	execOpenPlatform(t, f.ctx, f.db, `UPDATE event_outbox SET
        occurred_at=CASE WHEN event_id='missing' THEN now()-interval '8 days' ELSE occurred_at END,
        customer_payload=CASE event_id
          WHEN 'missing' THEN NULL
          WHEN 'tail' THEN NULL
          WHEN 'wrong-project' THEN jsonb_set(customer_payload,'{project_id}','"other"')
          WHEN 'wrong-name' THEN jsonb_set(customer_payload,'{type}','"work_item.created"')
          WHEN 'wrong-id' THEN jsonb_set(customer_payload,'{event_id}','"other"')
          ELSE customer_payload END
        WHERE tenant_id=$1 AND project_id=$2`, f.owner.TenantID(), f.project)
	page, err := f.service.EventSubscriptionEvents(f.ctx, f.reader, sub.ID, openplatformbiz.EventFeedQuery{Limit: 1})
	mustOpenPlatform(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != "visible" || page.HasMore || page.Items[0].Resource.Revision != 1 {
		t.Fatal("unbound snapshots affected feed contents or pagination")
	}
	next, err := f.service.EventSubscriptionEvents(f.ctx, f.reader, sub.ID, openplatformbiz.EventFeedQuery{Cursor: page.NextCursor})
	mustOpenPlatform(t, err)
	if len(next.Items) != 0 || next.HasMore {
		t.Fatal("private tail became visible")
	}
}

-- Bind the subscription's first feed read to the same history as its start cursor.
ALTER TABLE event_subscriptions ADD COLUMN start_event_id text;

UPDATE event_subscriptions AS subscription
SET start_event_id = event.event_id
FROM event_outbox AS event
WHERE (event.tenant_id, event.project_id, event.position) =
      (subscription.tenant_id, subscription.project_id, subscription.start_position);

ALTER TABLE event_subscriptions ADD CONSTRAINT event_subscriptions_start_anchor_check CHECK (
    start_event_id IS NULL OR (start_position > 0 AND octet_length(start_event_id) BETWEEN 1 AND 128)
);

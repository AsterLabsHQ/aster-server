ALTER TABLE event_webhook_deliveries
    ADD CONSTRAINT webhook_delivery_attempt_metadata
        CHECK ((attempt_count > 0) = (last_attempt_at IS NOT NULL)),
    ADD CONSTRAINT webhook_delivery_cycle_deadline
        CHECK ((cycle_attempts > 0) = (deadline_at IS NOT NULL)),
    ADD CONSTRAINT webhook_delivery_status_cycle
        CHECK (status = 'canceled' OR (status = 'pending') = (cycle_attempts = 0));

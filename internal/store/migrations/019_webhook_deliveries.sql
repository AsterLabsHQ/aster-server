CREATE TABLE event_webhook_dispatch_progress (
    tenant_id text NOT NULL,
    subscription_id text NOT NULL,
    position bigint NOT NULL CHECK (position >= 0),
    scanned_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, subscription_id),
    FOREIGN KEY (tenant_id, subscription_id) REFERENCES event_subscriptions (tenant_id, id)
);

CREATE TABLE event_webhook_deliveries (
    tenant_id text NOT NULL,
    subscription_id text NOT NULL,
    id text NOT NULL,
    event_id text NOT NULL,
    event_type text NOT NULL,
    outbox_position bigint NOT NULL CHECK (outbox_position > 0),
    payload jsonb NOT NULL CHECK (jsonb_typeof(payload) = 'object'),
    occurred_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    status text NOT NULL CHECK (status IN ('pending', 'leased', 'retrying', 'delivered', 'failed', 'canceled')),
    attempt_count integer NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
    cycle_attempts integer NOT NULL DEFAULT 0 CHECK (cycle_attempts BETWEEN 0 AND attempt_count),
    deadline_at timestamptz,
    next_attempt_at timestamptz,
    last_attempt_at timestamptz,
    lease_expires_at timestamptz,
    lease_token text,
    finished_at timestamptz,
    last_status_code integer CHECK (last_status_code BETWEEN 100 AND 599),
    failure_reason text NOT NULL DEFAULT '' CHECK (failure_reason IN ('', 'network_error', 'timeout', 'unsafe_endpoint',
        'signing_unavailable', 'delivery_error', 'http_status', 'retry_window_exhausted', 'authorization_revoked')),
    PRIMARY KEY (tenant_id, subscription_id, id),
    UNIQUE (tenant_id, subscription_id, event_id),
    UNIQUE (tenant_id, subscription_id, outbox_position),
    FOREIGN KEY (tenant_id, subscription_id) REFERENCES event_subscriptions (tenant_id, id),
    CHECK ((status IN ('pending', 'retrying')) = (next_attempt_at IS NOT NULL)),
    CHECK ((status = 'leased') = (lease_expires_at IS NOT NULL)),
    CHECK ((status = 'leased') = (lease_token IS NOT NULL)),
    CHECK ((status IN ('delivered', 'failed', 'canceled')) = (finished_at IS NOT NULL))
);

CREATE INDEX event_webhook_due ON event_webhook_deliveries ((COALESCE(next_attempt_at, lease_expires_at)), outbox_position, id)
    WHERE status IN ('pending', 'retrying', 'leased');

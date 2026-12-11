ALTER TABLE record_import_sessions ADD COLUMN source_date_1904 boolean NOT NULL DEFAULT false;

CREATE INDEX record_import_sessions_incomplete_project
    ON record_import_sessions (tenant_id, project_id) WHERE status IN ('pending','running');
CREATE INDEX record_import_sessions_incomplete_installation
    ON record_import_sessions (tenant_id, actor_installation_id)
    WHERE status IN ('pending','running') AND actor_installation_id IS NOT NULL;

CREATE TABLE background_job_leases (
    queue_kind text NOT NULL CHECK (queue_kind <> ''),
    tenant_id text NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    scope_id text NOT NULL,
    job_key text NOT NULL CHECK (job_key <> ''),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    available_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    blocked_at timestamptz,
    lease_token uuid,
    leased_until timestamptz,
    failure_code text CHECK (failure_code ~ '^[a-z0-9_]{1,80}$'),
    PRIMARY KEY (queue_kind, tenant_id, scope_id, job_key),
    CHECK ((lease_token IS NULL) = (leased_until IS NULL)),
    CHECK (blocked_at IS NULL OR (lease_token IS NULL AND attempts > 0))
);

CREATE INDEX background_job_leases_tenant ON background_job_leases (tenant_id);
CREATE INDEX background_job_leases_expiry ON background_job_leases (leased_until)
    WHERE leased_until IS NOT NULL;

CREATE TABLE job_delivery_scopes (
    queue_kind text NOT NULL CHECK (queue_kind IN ('webhook_delivery', 'notification_channel_delivery')),
    tenant_id text NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    route_key text NOT NULL,
    last_claimed_at timestamptz NOT NULL DEFAULT '-infinity',
    consecutive_timeouts integer NOT NULL DEFAULT 0 CHECK (consecutive_timeouts BETWEEN 0 AND 3),
    blocked_until timestamptz,
    PRIMARY KEY (queue_kind, tenant_id, route_key),
    CHECK (route_key <> '' OR (consecutive_timeouts = 0 AND blocked_until IS NULL))
);

CREATE INDEX job_delivery_scopes_tenant ON job_delivery_scopes (tenant_id);
CREATE INDEX event_webhook_deliveries_leased_routes
    ON event_webhook_deliveries (tenant_id, lease_expires_at, subscription_id) WHERE status = 'leased';
CREATE INDEX notification_channel_deliveries_leased_routes
    ON notification_channel_deliveries (tenant_id, lease_expires_at, space_id, channel_id) WHERE status = 'leased';

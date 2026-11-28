CREATE TABLE tenant_work_calendar_revisions (
    tenant_id text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    revision bigint NOT NULL CHECK (revision > 0),
    settings jsonb NOT NULL CHECK (
        jsonb_typeof(settings) = 'object'
        AND jsonb_typeof(settings -> 'workingWeekdays') IS NOT DISTINCT FROM 'array'
        AND jsonb_typeof(settings -> 'rules') IS NOT DISTINCT FROM 'array'
    ),
    actor_member_id text NOT NULL,
    request_id text NOT NULL,
    published_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, revision),
    FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members (tenant_id, id)
);

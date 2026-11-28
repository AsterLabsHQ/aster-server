CREATE TABLE cross_project_plan_schedule_applications (
    tenant_id text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    id text NOT NULL,
    actor_member_id text NOT NULL,
    actor_app_id text NOT NULL,
    actor_installation_id text NOT NULL,
    receipt jsonb NOT NULL CHECK (jsonb_typeof(receipt) = 'object'),
    undo_result jsonb CHECK (jsonb_typeof(undo_result) = 'object'),
    created_at timestamptz NOT NULL DEFAULT now(),
    undone_at timestamptz,
    PRIMARY KEY (tenant_id, id),
    CHECK ((undone_at IS NULL) = (undo_result IS NULL))
);

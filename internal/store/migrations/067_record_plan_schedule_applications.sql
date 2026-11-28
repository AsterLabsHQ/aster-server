CREATE TABLE record_plan_schedule_applications (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id text NOT NULL,
    id text NOT NULL,
    actor_member_id text NOT NULL,
    actor_app_id text NOT NULL,
    actor_installation_id text NOT NULL,
    receipt jsonb NOT NULL CHECK (jsonb_typeof(receipt) = 'object'),
    undo_result jsonb CHECK (jsonb_typeof(undo_result) = 'object'),
    created_at timestamptz NOT NULL DEFAULT now(),
    undone_at timestamptz,
    PRIMARY KEY (tenant_id, project_id, record_id, id),
    FOREIGN KEY (tenant_id, project_id, record_id)
        REFERENCES records (tenant_id, project_id, id) ON DELETE CASCADE,
    CHECK ((undone_at IS NULL) = (undo_result IS NULL))
);

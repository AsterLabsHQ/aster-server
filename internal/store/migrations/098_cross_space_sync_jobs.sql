CREATE TABLE cross_space_sync_jobs (
    tenant_id text NOT NULL,
    id text NOT NULL DEFAULT gen_random_uuid()::text,
    source_event_id text NOT NULL,
    relation_id text NOT NULL,
    direction text NOT NULL,
    grant_revision bigint NOT NULL CHECK (grant_revision > 0),
    rule_revision bigint NOT NULL CHECK (rule_revision > 0),
    source_definition_revision bigint NOT NULL CHECK (source_definition_revision > 0),
    target_definition_revision bigint NOT NULL CHECK (target_definition_revision > 0),
    edge_id text NOT NULL,
    source_project_id text NOT NULL,
    source_project_revision bigint NOT NULL CHECK (source_project_revision > 0),
    source_record_id text NOT NULL,
    source_revision bigint NOT NULL CHECK (source_revision > 0),
    target_project_id text NOT NULL,
    target_project_revision bigint NOT NULL CHECK (target_project_revision > 0),
    target_record_id text NOT NULL,
    target_revision bigint NOT NULL CHECK (target_revision > 0),
    field_ids text[] NOT NULL,
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'succeeded', 'skipped', 'failed')),
    code text NOT NULL DEFAULT '' CHECK (length(code) <= 80),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    PRIMARY KEY (tenant_id, id),
    UNIQUE (tenant_id, target_project_id, target_record_id, id),
    UNIQUE (tenant_id, source_event_id, edge_id, direction),
    FOREIGN KEY (tenant_id, relation_id, direction)
        REFERENCES cross_space_sync_directions (tenant_id, relation_id, direction),
    FOREIGN KEY (tenant_id, source_project_id, source_event_id) REFERENCES audit_events (tenant_id, project_id, id),
    CHECK (source_project_id <> target_project_id),
    CHECK (cardinality(field_ids) BETWEEN 1 AND 80 AND array_position(field_ids, NULL) IS NULL),
    CHECK ((status = 'pending') = (finished_at IS NULL))
);

-- Edge and receiver record identifiers are historical observations. The command
-- holds only the source project lock, and must not acquire receiver FK locks.
CREATE INDEX cross_space_sync_jobs_due ON cross_space_sync_jobs (next_attempt_at, created_at, tenant_id, id)
    WHERE status = 'pending';
CREATE INDEX cross_space_sync_jobs_target ON cross_space_sync_jobs
    (tenant_id, target_project_id, target_record_id, created_at DESC, id DESC);
CREATE INDEX cross_space_sync_jobs_direction_receipts ON cross_space_sync_jobs
    (tenant_id, relation_id, direction, created_at DESC, id DESC);

ALTER TABLE audit_events
    ADD COLUMN actor_cross_space_sync_job_id text,
    ADD CONSTRAINT audit_events_cross_space_sync_job_fk
        FOREIGN KEY (tenant_id, project_id, resource_id, actor_cross_space_sync_job_id)
        REFERENCES cross_space_sync_jobs (tenant_id, target_project_id, target_record_id, id),
    DROP CONSTRAINT audit_events_actor_identity,
    ADD CONSTRAINT audit_events_actor_identity CHECK (
        (actor_cross_space_sync_job_id IS NULL AND (
            (actor_member_id IS NOT NULL AND actor_application_id IS NULL AND actor_installation_id IS NULL)
            OR (actor_member_id IS NULL AND actor_application_id IS NOT NULL AND actor_installation_id IS NOT NULL)
            OR (event_type = 'work_item.node_activated' AND request_id = 'cross-project-node-start'
                AND actor_member_id IS NULL AND actor_application_id IS NULL AND actor_installation_id IS NULL)
        ))
        OR (actor_cross_space_sync_job_id IS NOT NULL AND event_type = 'work_item.updated' AND resource_type = 'work_item'
            AND actor_member_id IS NULL AND actor_application_id IS NULL AND actor_installation_id IS NULL
            AND actor_automation_run_id IS NULL)
    );

CREATE UNIQUE INDEX audit_events_cross_space_sync_job ON audit_events (tenant_id, actor_cross_space_sync_job_id)
    WHERE actor_cross_space_sync_job_id IS NOT NULL;
CREATE INDEX audit_events_sync_record_changes ON audit_events (tenant_id, project_id, resource_id, resource_revision)
    WHERE resource_type = 'work_item' AND event_type = 'work_item.updated' AND private_changes IS NOT NULL;

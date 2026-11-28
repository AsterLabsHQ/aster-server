DO $$
DECLARE
    kind_constraint text;
BEGIN
    SELECT conname INTO STRICT kind_constraint
    FROM pg_constraint
    WHERE conrelid = 'cross_project_plan_dependencies'::regclass
        AND contype = 'c'
        AND pg_get_constraintdef(oid) LIKE '%finish_to_start%';

    EXECUTE format('ALTER TABLE cross_project_plan_dependencies DROP CONSTRAINT %I', kind_constraint);
END;
$$;

ALTER TABLE cross_project_plan_dependencies
    ADD CONSTRAINT cross_project_plan_dependencies_kind
        CHECK (kind IN ('finish_to_start', 'finish_to_finish'));

ALTER TABLE audit_events
    DROP CONSTRAINT audit_events_actor_identity,
    ADD CONSTRAINT audit_events_actor_identity CHECK (
        (actor_member_id IS NOT NULL AND actor_application_id IS NULL AND actor_installation_id IS NULL)
        OR (actor_member_id IS NULL AND actor_application_id IS NOT NULL AND actor_installation_id IS NOT NULL)
        OR (event_type = 'work_item.node_activated' AND request_id = 'cross-project-node-start'
            AND actor_member_id IS NULL AND actor_application_id IS NULL AND actor_installation_id IS NULL)
    );

CREATE TABLE cross_project_node_start_jobs (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id text NOT NULL,
    ready_at timestamptz NOT NULL DEFAULT now(),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records (tenant_id, project_id, id) ON DELETE CASCADE
);

CREATE INDEX cross_project_node_start_jobs_ready ON cross_project_node_start_jobs (ready_at, id);
CREATE INDEX cross_project_node_start_jobs_target ON cross_project_node_start_jobs (tenant_id, project_id, record_id);

-- Append jobs in the source transaction, allowing different sources to wake the same target independently.
CREATE FUNCTION enqueue_cross_project_node_start_jobs(
    source_tenant text, source_project text, source_record text, source_node text
) RETURNS void LANGUAGE sql AS $$
    INSERT INTO cross_project_node_start_jobs (tenant_id, project_id, record_id)
    SELECT DISTINCT source_tenant, dependency.target_project_id, dependency.target_record_id
    FROM cross_project_plan_dependencies dependency
    WHERE (dependency.tenant_id, dependency.predecessor_project_id, dependency.predecessor_record_id, dependency.predecessor_node_id)
        = (source_tenant, source_project, source_record, source_node)
        AND dependency.target_node_id <> '' AND dependency.kind = 'finish_to_start';
$$;

CREATE FUNCTION enqueue_cross_project_node_starts_from_task() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM enqueue_cross_project_node_start_jobs(NEW.tenant_id, NEW.project_id, NEW.id, '');
    RETURN NEW;
END;
$$;

-- A different pinned workflow can change a task's status category without changing its status ID.
CREATE TRIGGER cross_project_node_starts_after_task_change
    AFTER UPDATE OF status, flow_key, flow_revision_override, config_revision, type_id ON records
    FOR EACH ROW
    WHEN ((OLD.status, OLD.flow_key, OLD.flow_config_revision, OLD.config_revision, OLD.type_id)
        IS DISTINCT FROM (NEW.status, NEW.flow_key, NEW.flow_config_revision, NEW.config_revision, NEW.type_id))
    EXECUTE FUNCTION enqueue_cross_project_node_starts_from_task();

CREATE FUNCTION enqueue_cross_project_node_starts_from_attempt() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF OLD.current_node_id = NEW.current_node_id AND OLD.snapshot->>'state' = 'completed' THEN
            RETURN NEW;
        END IF;
    END IF;

    PERFORM enqueue_cross_project_node_start_jobs(NEW.tenant_id, NEW.project_id, NEW.record_id, NEW.current_node_id);
    RETURN NEW;
END;
$$;

CREATE TRIGGER cross_project_node_starts_after_node_completion
    AFTER INSERT OR UPDATE OF snapshot ON record_node_attempts
    FOR EACH ROW
    WHEN (NEW.current_node_id IS NOT NULL AND NEW.snapshot->>'state' = 'completed')
    EXECUTE FUNCTION enqueue_cross_project_node_starts_from_attempt();

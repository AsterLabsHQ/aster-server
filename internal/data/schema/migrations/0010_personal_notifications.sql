-- aster:phase=expand
-- Personal in-app notification receipts (assignment, active node handler, due
-- reminders) and per-member delivery preferences. Members and projects belong
-- to other services, so cross-service foreign keys are omitted.

ALTER TABLE member_notifications
    DROP CONSTRAINT member_notifications_merge_check,
    ADD CONSTRAINT member_notifications_merge_check CHECK (
        latest_at >= created_at AND merge_count > 0
        AND ((latest_source_id IS NOT NULL) = (kind IN (
            'automation_work_item', 'followed_work_item',
            'work_item_assigned', 'work_item_node_assigned', 'work_item_due'
        )))
        AND (latest_source_id IS NOT NULL OR (merge_count = 1 AND latest_at = created_at))
    );

CREATE TABLE member_personal_notifications (
    tenant_id text NOT NULL,
    notification_id text NOT NULL,
    recipient_member_id text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('work_item_assigned', 'work_item_node_assigned', 'work_item_due')),
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    source_id text NOT NULL,
    event_id text,
    event_type text,
    source_node_id text,
    source_node_attempt integer,
    source_flow_key text,
    source_flow_config_revision bigint,
    due_phase text,
    due_date date,
    PRIMARY KEY (tenant_id, project_id, record_id, kind, source_id, recipient_member_id),
    UNIQUE (tenant_id, notification_id, source_id),
    CONSTRAINT member_personal_notifications_header_fkey FOREIGN KEY (tenant_id, notification_id, recipient_member_id, kind)
        REFERENCES member_notifications (tenant_id, id, recipient_member_id, kind) ON DELETE CASCADE,
    CONSTRAINT member_personal_notifications_source_id_check CHECK (char_length(source_id) BETWEEN 1 AND 256),
    CONSTRAINT member_personal_notifications_event_check CHECK (
        (kind = 'work_item_due' AND event_id IS NULL AND event_type IS NULL
            AND due_phase IN ('due_soon', 'overdue') AND due_date IS NOT NULL)
        OR (kind IN ('work_item_assigned', 'work_item_node_assigned')
            AND event_id IS NOT NULL AND event_type IS NOT NULL
            AND due_phase IS NULL AND due_date IS NULL)
    ),
    CONSTRAINT member_personal_notifications_node_check CHECK (
        (kind = 'work_item_assigned' AND num_nonnulls(source_node_id, source_node_attempt, source_flow_key, source_flow_config_revision) = 0)
        OR (kind = 'work_item_node_assigned'
            AND num_nonnulls(source_node_id, source_node_attempt, source_flow_key, source_flow_config_revision) = 4
            AND (source_node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'
            AND source_node_attempt > 0 AND source_flow_config_revision >= 0)
        OR (kind = 'work_item_due' AND (
            num_nonnulls(source_node_id, source_node_attempt, source_flow_key, source_flow_config_revision) = 0
            OR (num_nonnulls(source_node_id, source_node_attempt, source_flow_key, source_flow_config_revision) = 4
                AND (source_node_id COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'
                AND source_node_attempt > 0 AND source_flow_config_revision >= 0)))
    )
);

CREATE INDEX member_personal_notifications_event_recipient_idx
    ON member_personal_notifications (tenant_id, project_id, event_id, recipient_member_id)
    WHERE event_id IS NOT NULL;

CREATE TABLE member_notification_preferences (
    tenant_id text NOT NULL,
    member_id text NOT NULL,
    assigned_enabled boolean NOT NULL DEFAULT true,
    node_enabled boolean NOT NULL DEFAULT true,
    due_enabled boolean NOT NULL DEFAULT true,
    mention_enabled boolean NOT NULL DEFAULT true,
    followed_enabled boolean NOT NULL DEFAULT true,
    automation_enabled boolean NOT NULL DEFAULT true,
    review_issue_enabled boolean NOT NULL DEFAULT true,
    metric_digest_enabled boolean NOT NULL DEFAULT true,
    record_import_enabled boolean NOT NULL DEFAULT true,
    space_access_enabled boolean NOT NULL DEFAULT true,
    agent_enabled boolean NOT NULL DEFAULT true,
    muted_project_ids text[] NOT NULL DEFAULT '{}'::text[],
    revision bigint NOT NULL DEFAULT 1,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, member_id),
    CONSTRAINT member_notification_preferences_muted_projects_check CHECK (cardinality(muted_project_ids) <= 200),
    CONSTRAINT member_notification_preferences_revision_check CHECK (revision > 0)
);

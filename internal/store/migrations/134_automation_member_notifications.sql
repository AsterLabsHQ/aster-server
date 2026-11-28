-- The immutable run already pins the originating work item. Copy only the
-- authored message and the selected recipient into the notification subtype.
CREATE TABLE member_automation_notifications (
    tenant_id text NOT NULL,
    notification_id text NOT NULL,
    project_id text NOT NULL,
    run_id text NOT NULL,
    recipient_member_id text NOT NULL,
    kind text NOT NULL CHECK (kind = 'automation_work_item'),
    message text NOT NULL CHECK (message = btrim(message) AND message ~ '[^[:space:]]'
        AND char_length(message) BETWEEN 1 AND 500),
    PRIMARY KEY (tenant_id, notification_id),
    UNIQUE (tenant_id, project_id, run_id, recipient_member_id),
    FOREIGN KEY (tenant_id, notification_id, recipient_member_id, kind)
        REFERENCES member_notifications (tenant_id, id, recipient_member_id, kind),
    FOREIGN KEY (tenant_id, project_id, run_id) REFERENCES automation_runs (tenant_id, project_id, id)
);

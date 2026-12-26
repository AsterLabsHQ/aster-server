-- aster:phase=expand
-- Ordinary space membership does not disclose the project directory.
ALTER TABLE projects ADD COLUMN access_requests_enabled boolean NOT NULL DEFAULT false;

CREATE TABLE project_access_requests (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL CHECK ((id COLLATE "C") ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
    applicant_member_id text NOT NULL,
    applicant_name text NOT NULL,
    requested_role text NOT NULL CHECK (requested_role IN ('viewer', 'editor')),
    reason text NOT NULL DEFAULT '' CHECK (char_length(reason) <= 500),
    idempotency_key text NOT NULL CHECK ((idempotency_key COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'),
    status text NOT NULL DEFAULT 'pending',
    revision bigint NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    granted_role text CHECK (granted_role IN ('viewer', 'editor')),
    decided_by_member_id text CHECK (decided_by_member_id <> applicant_member_id),
    decided_by_name text,
    decided_at timestamptz,
    PRIMARY KEY (tenant_id, project_id, id),
    UNIQUE (tenant_id, project_id, applicant_member_id, idempotency_key),
    CONSTRAINT project_access_requests_project_fkey FOREIGN KEY (tenant_id, project_id)
        REFERENCES projects (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT project_access_requests_state_check CHECK (
        status IN ('pending', 'approved', 'rejected', 'withdrawn', 'closed')
        AND revision = CASE WHEN status = 'pending' THEN 1 ELSE 2 END
        AND (decided_at IS NULL) = (status = 'pending')
        AND (decided_by_member_id IS NOT NULL) = (status IN ('approved', 'rejected'))
        AND (decided_by_name IS NOT NULL) = (decided_by_member_id IS NOT NULL)
        AND (granted_role IS NOT NULL) = (status = 'approved')
    )
);

CREATE UNIQUE INDEX project_access_requests_pending_idx
    ON project_access_requests (tenant_id, project_id, applicant_member_id) WHERE status = 'pending';
CREATE INDEX project_access_requests_review_idx
    ON project_access_requests (tenant_id, project_id, status, created_at DESC, id DESC);
CREATE INDEX project_access_requests_mine_idx
    ON project_access_requests (tenant_id, project_id, applicant_member_id, created_at DESC, id DESC);
CREATE INDEX project_access_requests_mine_status_idx
    ON project_access_requests (tenant_id, project_id, applicant_member_id, status, created_at DESC, id DESC);

-- The inbox owns its delivery state. Project and identity references stay local to the command.
CREATE TABLE member_project_access_notifications (
    tenant_id text NOT NULL,
    notification_id text NOT NULL,
    project_id text NOT NULL,
    request_id text NOT NULL,
    recipient_member_id text NOT NULL,
    kind text NOT NULL,
    applicant_member_id text NOT NULL,
    status text NOT NULL CHECK (status IN ('pending', 'approved', 'rejected', 'withdrawn', 'closed')),
    PRIMARY KEY (tenant_id, notification_id),
    UNIQUE (tenant_id, project_id, request_id, recipient_member_id, kind),
    CONSTRAINT member_project_access_notifications_header_fkey
        FOREIGN KEY (tenant_id, notification_id, recipient_member_id, kind)
        REFERENCES member_notifications (tenant_id, id, recipient_member_id, kind) ON DELETE CASCADE,
    CONSTRAINT member_project_access_notifications_recipient_check CHECK (
        (kind = 'project_access_review' AND recipient_member_id <> applicant_member_id)
        OR (kind = 'project_access_result' AND recipient_member_id = applicant_member_id AND status <> 'pending')
    )
);

CREATE INDEX member_project_access_notifications_pending_idx
    ON member_project_access_notifications (tenant_id, project_id) WHERE status = 'pending';

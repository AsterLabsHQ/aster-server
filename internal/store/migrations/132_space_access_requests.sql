CREATE TABLE space_access_policies (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    PRIMARY KEY (tenant_id, space_id),
    FOREIGN KEY (tenant_id, space_id) REFERENCES spaces (tenant_id, id)
);

CREATE TABLE space_access_policy_approvers (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    member_id text NOT NULL,
    PRIMARY KEY (tenant_id, space_id, member_id),
    FOREIGN KEY (tenant_id, space_id) REFERENCES space_access_policies (tenant_id, space_id),
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members (tenant_id, id)
);

CREATE TABLE space_access_requests (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    id text NOT NULL CHECK (id COLLATE "C" ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
    applicant_member_id text NOT NULL,
    reason text NOT NULL CHECK (char_length(btrim(reason)) BETWEEN 1 AND 500),
    status text NOT NULL DEFAULT 'pending',
    idempotency_key text NOT NULL CHECK (idempotency_key COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'),
    replaces_request_id text CHECK (replaces_request_id <> id),
    decided_by_member_id text,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    decided_at timestamptz,
    PRIMARY KEY (tenant_id, space_id, id),
    UNIQUE (tenant_id, space_id, applicant_member_id, id),
    UNIQUE (tenant_id, space_id, applicant_member_id, idempotency_key),
    UNIQUE (tenant_id, space_id, replaces_request_id),
    FOREIGN KEY (tenant_id, space_id) REFERENCES spaces (tenant_id, id),
    FOREIGN KEY (tenant_id, applicant_member_id) REFERENCES tenant_members (tenant_id, id),
    FOREIGN KEY (tenant_id, decided_by_member_id) REFERENCES tenant_members (tenant_id, id),
    FOREIGN KEY (tenant_id, space_id, applicant_member_id, replaces_request_id)
        REFERENCES space_access_requests (tenant_id, space_id, applicant_member_id, id),
    CHECK ((status = 'pending' AND decided_by_member_id IS NULL AND decided_at IS NULL)
        OR (status = 'superseded' AND decided_by_member_id IS NULL AND decided_at IS NOT NULL)
        OR (status IN ('approved', 'rejected') AND decided_by_member_id IS NOT NULL AND decided_at IS NOT NULL))
);

CREATE UNIQUE INDEX space_access_requests_one_pending ON space_access_requests (tenant_id, space_id, applicant_member_id)
    WHERE status = 'pending';
CREATE INDEX space_access_requests_by_applicant ON space_access_requests (tenant_id, space_id, applicant_member_id, created_at DESC, id DESC);
CREATE INDEX space_access_requests_chronology ON space_access_requests (tenant_id, space_id, created_at DESC, id DESC);
CREATE INDEX space_access_requests_by_status ON space_access_requests (tenant_id, space_id, status, created_at DESC, id DESC);

-- Recipients record where submission notifications were meant to go. The
-- current policy and effective membership control review authorization.
CREATE TABLE space_access_request_recipients (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    request_id text NOT NULL,
    member_id text NOT NULL,
    PRIMARY KEY (tenant_id, space_id, request_id, member_id),
    FOREIGN KEY (tenant_id, space_id, request_id) REFERENCES space_access_requests (tenant_id, space_id, id),
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members (tenant_id, id)
);

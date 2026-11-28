-- Drain pre-upgrade writes in request/recipient order, then keep them out of
-- the backfill until the new triggers are visible to all serving versions.
LOCK TABLE space_access_requests, space_access_request_recipients IN SHARE ROW EXCLUSIVE MODE;

CREATE TABLE member_notifications (
    tenant_id text NOT NULL,
    id text NOT NULL CHECK (id COLLATE "C" ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
    recipient_member_id text NOT NULL,
    kind text NOT NULL,
    created_at timestamptz NOT NULL,
    read_at timestamptz,
    PRIMARY KEY (tenant_id, id),
    UNIQUE (tenant_id, id, recipient_member_id, kind),
    FOREIGN KEY (tenant_id, recipient_member_id) REFERENCES tenant_members (tenant_id, id)
);

CREATE INDEX member_notifications_recipient_chronology ON member_notifications
    (tenant_id, recipient_member_id, created_at DESC, id DESC);
CREATE INDEX member_notifications_recipient_unread ON member_notifications
    (tenant_id, recipient_member_id, created_at DESC, id DESC) WHERE read_at IS NULL;

CREATE TABLE member_space_access_notifications (
    tenant_id text NOT NULL,
    notification_id text NOT NULL,
    space_id text NOT NULL,
    request_id text NOT NULL,
    recipient_member_id text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('space_access_review', 'space_access_result')),
    review_recipient_member_id text GENERATED ALWAYS AS
        (CASE WHEN kind = 'space_access_review' THEN recipient_member_id END) STORED,
    result_applicant_member_id text GENERATED ALWAYS AS
        (CASE WHEN kind = 'space_access_result' THEN recipient_member_id END) STORED,
    PRIMARY KEY (tenant_id, notification_id),
    UNIQUE (tenant_id, space_id, request_id, recipient_member_id, kind),
    FOREIGN KEY (tenant_id, notification_id, recipient_member_id, kind)
        REFERENCES member_notifications (tenant_id, id, recipient_member_id, kind),
    FOREIGN KEY (tenant_id, space_id, request_id, review_recipient_member_id)
        REFERENCES space_access_request_recipients (tenant_id, space_id, request_id, member_id),
    FOREIGN KEY (tenant_id, space_id, result_applicant_member_id, request_id)
        REFERENCES space_access_requests (tenant_id, space_id, applicant_member_id, id)
);

-- Reconstruct recipients only where the request retained exact evidence.
-- Visibility and whether a review is actionable follow current policy and state.
WITH historical (tenant_id, space_id, request_id, recipient_member_id, kind, created_at) AS (
    SELECT r.tenant_id, r.space_id, r.id, recipient.member_id, 'space_access_review', r.created_at
    FROM space_access_requests r
    JOIN space_access_request_recipients recipient
        ON (recipient.tenant_id, recipient.space_id, recipient.request_id) = (r.tenant_id, r.space_id, r.id)
    UNION ALL
    SELECT tenant_id, space_id, id, applicant_member_id, 'space_access_result', decided_at
    FROM space_access_requests WHERE status IN ('approved', 'rejected')
), candidates AS MATERIALIZED (
    SELECT gen_random_uuid()::text AS notification_id, historical.* FROM historical
), inserted AS (
    INSERT INTO member_notifications (tenant_id, id, recipient_member_id, kind, created_at)
    SELECT tenant_id, notification_id, recipient_member_id, kind, created_at FROM candidates
    RETURNING tenant_id, id
)
INSERT INTO member_space_access_notifications (tenant_id, notification_id, space_id, request_id, recipient_member_id, kind)
SELECT c.tenant_id, c.notification_id, c.space_id, c.request_id, c.recipient_member_id, c.kind
FROM candidates c JOIN inserted i ON (i.tenant_id, i.id) = (c.tenant_id, c.notification_id);

-- Produce within the same transaction even when an older binary still writes
-- the access request tables during rollout. The transition table preserves
-- the exact recipients actually inserted by each submission.
CREATE FUNCTION produce_space_access_review_notifications() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    WITH candidates AS MATERIALIZED (
        SELECT gen_random_uuid()::text AS id, r.tenant_id, r.space_id, r.id AS request_id,
               recipient.member_id, r.created_at
        FROM submitted_recipients recipient
        JOIN space_access_requests r
            ON (r.tenant_id, r.space_id, r.id) = (recipient.tenant_id, recipient.space_id, recipient.request_id)
        WHERE NOT EXISTS (
            SELECT 1 FROM member_space_access_notifications n
            WHERE (n.tenant_id, n.space_id, n.request_id, n.recipient_member_id, n.kind) =
                (r.tenant_id, r.space_id, r.id, recipient.member_id, 'space_access_review')
        )
    ), inserted AS (
        INSERT INTO member_notifications (tenant_id, id, recipient_member_id, kind, created_at)
        SELECT tenant_id, id, member_id, 'space_access_review', created_at FROM candidates
        RETURNING tenant_id, id
    )
    INSERT INTO member_space_access_notifications (tenant_id, notification_id, space_id, request_id, recipient_member_id, kind)
    SELECT c.tenant_id, c.id, c.space_id, c.request_id, c.member_id, 'space_access_review'
    FROM candidates c JOIN inserted i ON (i.tenant_id, i.id) = (c.tenant_id, c.id);
    RETURN NULL;
END;
$$;

CREATE TRIGGER produce_space_access_review_notifications
AFTER INSERT ON space_access_request_recipients
REFERENCING NEW TABLE AS submitted_recipients
FOR EACH STATEMENT EXECUTE FUNCTION produce_space_access_review_notifications();

CREATE FUNCTION produce_space_access_result_notification() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    WITH inserted AS (
        INSERT INTO member_notifications (tenant_id, id, recipient_member_id, kind, created_at)
        SELECT NEW.tenant_id, gen_random_uuid()::text, NEW.applicant_member_id, 'space_access_result', NEW.decided_at
        WHERE NOT EXISTS (
            SELECT 1 FROM member_space_access_notifications n
            WHERE (n.tenant_id, n.space_id, n.request_id, n.recipient_member_id, n.kind) =
                (NEW.tenant_id, NEW.space_id, NEW.id, NEW.applicant_member_id, 'space_access_result')
        )
        RETURNING tenant_id, id, recipient_member_id
    )
    INSERT INTO member_space_access_notifications (tenant_id, notification_id, space_id, request_id, recipient_member_id, kind)
    SELECT tenant_id, id, NEW.space_id, NEW.id, recipient_member_id, 'space_access_result' FROM inserted;
    RETURN NULL;
END;
$$;

CREATE TRIGGER produce_space_access_result_notification
AFTER UPDATE OF status ON space_access_requests FOR EACH ROW
WHEN (OLD.status = 'pending' AND NEW.status IN ('approved', 'rejected'))
EXECUTE FUNCTION produce_space_access_result_notification();

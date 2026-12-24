-- aster:phase=expand
-- Creation idempotency receipt on the space row so a retried createSpace
-- returns the same space without a separate table.
ALTER TABLE spaces
    ADD COLUMN creation_idempotency_member_id text,
    ADD COLUMN creation_idempotency_key text,
    ADD COLUMN creation_request_hash bytea,
    ADD CONSTRAINT spaces_creation_idempotency_check CHECK (
        (creation_idempotency_member_id IS NULL AND creation_idempotency_key IS NULL AND creation_request_hash IS NULL)
        OR (creation_idempotency_member_id IS NOT NULL
            AND creation_idempotency_key IS NOT NULL
            AND creation_request_hash IS NOT NULL
            AND (creation_idempotency_key COLLATE "C") ~ '^[A-Za-z0-9_.-]{1,128}$'::text
            AND octet_length(creation_request_hash) = 32)
    );
CREATE UNIQUE INDEX spaces_creation_idempotency_idx
    ON spaces (tenant_id, creation_idempotency_member_id, creation_idempotency_key)
    WHERE creation_idempotency_key IS NOT NULL;

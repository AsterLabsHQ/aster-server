-- aster:phase=expand
-- Members name a session by this ID. The digest of its token stays private.
ALTER TABLE member_sessions
    ADD COLUMN id uuid NOT NULL DEFAULT gen_random_uuid();
CREATE UNIQUE INDEX member_sessions_id_idx ON member_sessions (tenant_id, id);

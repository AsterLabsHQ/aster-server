ALTER TABLE records
    ADD COLUMN recovered_revision bigint NOT NULL DEFAULT 0,
    ADD CONSTRAINT records_recovered_revision_valid CHECK (recovered_revision BETWEEN 0 AND revision);

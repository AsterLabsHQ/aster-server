CREATE TABLE project_record_number_series (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL CHECK (id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'),
    prefix text NOT NULL CHECK (prefix COLLATE "C" ~ '^[A-Z][A-Z0-9]{0,11}$'),
    next_number bigint NOT NULL DEFAULT 1 CHECK (next_number > 0),
    PRIMARY KEY (tenant_id, project_id, id),
    CONSTRAINT project_record_number_series_prefix_unique UNIQUE (tenant_id, project_id, prefix),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id)
);

CREATE FUNCTION reject_record_number_series_identity_change()
RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'work item numbering series identity is immutable' USING ERRCODE = '23514';
END;
$$;

CREATE TRIGGER project_record_number_series_immutable_identity
    BEFORE UPDATE OF tenant_id, project_id, id, prefix ON project_record_number_series
    FOR EACH ROW WHEN ((OLD.tenant_id, OLD.project_id, OLD.id, OLD.prefix)
        IS DISTINCT FROM (NEW.tenant_id, NEW.project_id, NEW.id, NEW.prefix))
    EXECUTE FUNCTION reject_record_number_series_identity_change();

ALTER TABLE records
    ADD COLUMN number_series_id text,
    ADD COLUMN record_number bigint,
    ADD CONSTRAINT records_number_series_pair CHECK (
        (number_series_id IS NULL) = (record_number IS NULL) AND (record_number IS NULL OR record_number > 0)
    ),
    ADD CONSTRAINT records_number_series_fk FOREIGN KEY (tenant_id, project_id, number_series_id)
        REFERENCES project_record_number_series (tenant_id, project_id, id);

CREATE UNIQUE INDEX records_project_number_unique ON records (tenant_id, project_id, number_series_id, record_number)
    WHERE number_series_id IS NOT NULL;

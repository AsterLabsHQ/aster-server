CREATE TABLE space_business_line_directories (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    PRIMARY KEY (tenant_id, space_id),
    FOREIGN KEY (tenant_id, space_id) REFERENCES spaces (tenant_id, id)
);

CREATE TABLE space_business_lines (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    id text NOT NULL,
    parent_id text CHECK (parent_id <> id),
    name text NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 120),
    sort_position integer NOT NULL CHECK (sort_position BETWEEN 0 AND 1000000),
    active boolean NOT NULL,
    PRIMARY KEY (tenant_id, space_id, id),
    FOREIGN KEY (tenant_id, space_id)
        REFERENCES space_business_line_directories (tenant_id, space_id),
    FOREIGN KEY (tenant_id, space_id, parent_id)
        REFERENCES space_business_lines (tenant_id, space_id, id) DEFERRABLE INITIALLY DEFERRED
);

ALTER TABLE projects ADD CONSTRAINT projects_business_line_space_unique UNIQUE (tenant_id, id, space_id);

ALTER TABLE records
    ADD COLUMN business_line_id text,
    ADD COLUMN business_line_space_id text,
    ADD CONSTRAINT records_business_line_columns_match CHECK ((business_line_id IS NULL) = (business_line_space_id IS NULL)),
    ADD CONSTRAINT records_business_line_fk FOREIGN KEY (tenant_id, business_line_space_id, business_line_id)
        REFERENCES space_business_lines (tenant_id, space_id, id),
    ADD CONSTRAINT records_business_line_project_space_fk FOREIGN KEY (tenant_id, project_id, business_line_space_id)
        REFERENCES projects (tenant_id, id, space_id);

CREATE INDEX records_by_business_line ON records (tenant_id, project_id, business_line_id, created_at, id)
    WHERE business_line_id IS NOT NULL;

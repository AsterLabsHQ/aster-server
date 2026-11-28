ALTER TABLE project_templates
    ADD COLUMN current_revision bigint CHECK (current_revision > 0),
    ADD COLUMN scope_space_id text GENERATED ALWAYS AS (COALESCE(space_id, '')) STORED,
    ADD CONSTRAINT project_templates_scoped_identity UNIQUE (tenant_id, id, scope_space_id);

CREATE TABLE project_template_drafts (
    tenant_id text NOT NULL,
    template_id text NOT NULL,
    draft_revision bigint NOT NULL CHECK (draft_revision > 0),
    source_project_id text,
    name text NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 120),
    description text NOT NULL CHECK (length(description) <= 500),
    space_id text,
    space_release_revision bigint,
    scope_space_id text GENERATED ALWAYS AS (COALESCE(space_id, '')) STORED,
    snapshot jsonb NOT NULL CHECK (jsonb_typeof(snapshot) = 'object'),
    PRIMARY KEY (tenant_id, template_id),
    FOREIGN KEY (tenant_id, template_id, scope_space_id) REFERENCES project_templates (tenant_id, id, scope_space_id),
    FOREIGN KEY (tenant_id, source_project_id) REFERENCES projects (tenant_id, id),
    FOREIGN KEY (tenant_id, space_id, source_project_id) REFERENCES projects (tenant_id, space_id, id),
    FOREIGN KEY (tenant_id, space_id, space_release_revision) REFERENCES space_config_releases (tenant_id, space_id, revision),
    CHECK ((space_id IS NULL) = (space_release_revision IS NULL))
);

CREATE TABLE project_template_revisions (
    tenant_id text NOT NULL,
    template_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    draft_revision bigint CHECK (draft_revision > 0),
    name text NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 120),
    description text NOT NULL CHECK (length(description) <= 500),
    space_id text,
    space_release_revision bigint,
    scope_space_id text GENERATED ALWAYS AS (COALESCE(space_id, '')) STORED,
    snapshot jsonb NOT NULL CHECK (jsonb_typeof(snapshot) = 'object'),
    published_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, template_id, revision),
    UNIQUE (tenant_id, template_id, draft_revision),
    FOREIGN KEY (tenant_id, template_id, scope_space_id) REFERENCES project_templates (tenant_id, id, scope_space_id),
    FOREIGN KEY (tenant_id, space_id, space_release_revision) REFERENCES space_config_releases (tenant_id, space_id, revision),
    CHECK ((space_id IS NULL) = (space_release_revision IS NULL))
);

WITH source_projects AS (
    SELECT DISTINCT ON (event.tenant_id, event.resource_id) event.tenant_id, event.resource_id AS template_id, project.id, project.space_id
    FROM audit_events event
    JOIN projects project ON (project.tenant_id, project.id) = (event.tenant_id, event.project_id)
    WHERE event.event_type = 'project.template_created' AND event.resource_type = 'project_template'
    ORDER BY event.tenant_id, event.resource_id, event.occurred_at, event.id
)
INSERT INTO project_template_drafts (tenant_id, template_id, draft_revision, source_project_id, name, description, space_id, space_release_revision, snapshot)
SELECT template.tenant_id, template.id, 1, source.id, template.name, template.description, template.space_id, template.space_release_revision, template.snapshot
FROM project_templates template
LEFT JOIN source_projects source ON (source.tenant_id, source.template_id) = (template.tenant_id, template.id)
    AND (template.space_id IS NULL OR source.space_id = template.space_id);

INSERT INTO project_template_revisions (tenant_id, template_id, revision, draft_revision, name, description, space_id, space_release_revision, snapshot, published_at)
SELECT tenant_id, id, 1, 1, name, description, space_id, space_release_revision, snapshot, created_at FROM project_templates;

UPDATE project_templates SET current_revision = 1;

ALTER TABLE project_templates ADD CONSTRAINT project_template_current_revision_fk
    FOREIGN KEY (tenant_id, id, current_revision) REFERENCES project_template_revisions (tenant_id, template_id, revision);

ALTER TABLE projects
    ADD COLUMN template_id text,
    ADD COLUMN template_revision bigint,
    ADD CONSTRAINT project_template_revision_pair CHECK ((template_id IS NULL) = (template_revision IS NULL)),
    ADD CONSTRAINT projects_template_revision_fk FOREIGN KEY (tenant_id, template_id, template_revision)
        REFERENCES project_template_revisions (tenant_id, template_id, revision);

CREATE INDEX projects_by_template_revision ON projects (tenant_id, template_id, template_revision) WHERE template_id IS NOT NULL;

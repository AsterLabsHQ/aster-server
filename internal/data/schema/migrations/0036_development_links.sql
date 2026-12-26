-- aster:phase=expand
-- The address identifies a branch, commit or pull request within a project.
CREATE TABLE record_development_links (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id uuid NOT NULL,
    id uuid NOT NULL,
    kind text NOT NULL CHECK (kind IN ('branch', 'commit', 'pull_request')),
    url text NOT NULL CHECK (octet_length(url) BETWEEN 1 AND 2048),
    title text NOT NULL CHECK (char_length(title) BETWEEN 1 AND 300),
    state text CHECK (state IN ('draft', 'open', 'merged', 'closed')),
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (tenant_id, project_id, record_id, id),
    CONSTRAINT record_development_links_url_key UNIQUE (tenant_id, project_id, url, record_id),
    CONSTRAINT record_development_links_state_required_check CHECK ((kind = 'pull_request') = (state IS NOT NULL)),
    CONSTRAINT record_development_links_record_fkey FOREIGN KEY (tenant_id, project_id, record_id)
        REFERENCES records (tenant_id, project_id, id) ON DELETE CASCADE
);

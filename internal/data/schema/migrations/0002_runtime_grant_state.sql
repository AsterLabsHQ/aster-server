-- aster:phase=expand
CREATE TABLE runtime_active_grants (
    role_name text NOT NULL,
    object_name text NOT NULL,
    owner_service text NOT NULL,
    permissions text NOT NULL CHECK (permissions <> ''),
    task text NOT NULL,
    role_grants_checksum text NOT NULL CHECK (role_grants_checksum <> ''),
    lock_column text,
    grants_version bigint NOT NULL CHECK (grants_version > 0),
    min_compatible_grants_version bigint NOT NULL CHECK (
        min_compatible_grants_version BETWEEN 0 AND grants_version
    ),
    PRIMARY KEY (role_name, object_name),
    CHECK (object_name NOT IN ('schema_migrations', 'runtime_active_grants'))
);
REVOKE ALL ON runtime_active_grants FROM PUBLIC;

DO $runtime$
DECLARE
    app oid := current_schema()::regnamespace;
    unsafe text;
BEGIN
    -- Validate every lock column before the runtime grant views are installed.
    SELECT required.name INTO unsafe
    FROM unnest(ARRAY[
        'account_sessions', 'agent_limits', 'agent_runtimes', 'agents',
        'application_installations', 'application_project_grants', 'cross_space_relations',
        'file_objects', 'platform_admins', 'project_members', 'projects', 'records',
        'space_business_line_directories', 'spaces', 'tenant_admins', 'tenant_members',
        'tenant_permission_groups', 'tenant_planning_teams', 'tenants', 'users'
    ]) AS required(name)
    LEFT JOIN pg_class c ON c.relnamespace = app AND c.relname::text = required.name AND c.relkind = 'r'
    LEFT JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = 'runtime_lock'
        AND a.attnum > 0 AND NOT a.attisdropped
    WHERE a.attnum IS NULL OR a.atttypid <> 'boolean'::regtype
       OR a.attnotnull OR a.atthasdef OR a.attgenerated <> '' OR a.attidentity <> ''
       OR NOT EXISTS (
           SELECT FROM pg_constraint k WHERE k.conrelid = c.oid AND k.contype = 'c'
               AND k.convalidated AND pg_get_expr(k.conbin, k.conrelid) = '(runtime_lock IS NULL)'
       )
       OR EXISTS (SELECT FROM pg_constraint k WHERE k.conrelid = c.oid
                  AND k.contype IN ('p', 'u', 'f') AND a.attnum = ANY(k.conkey))
       OR EXISTS (SELECT FROM pg_index i WHERE i.indrelid = c.oid
                  AND i.indisunique AND a.attnum = ANY(i.indkey))
    LIMIT 1;
    IF unsafe IS NOT NULL THEN
        RAISE EXCEPTION 'unsafe or missing baseline runtime lock column: %', unsafe;
    END IF;

    -- Baseline functions have PostgreSQL's default PUBLIC execute grant
    -- until the first provision. Keep the pre-provision window closed too.
    EXECUTE format('REVOKE EXECUTE ON ALL ROUTINES IN SCHEMA %I FROM PUBLIC', current_schema());
END
$runtime$;

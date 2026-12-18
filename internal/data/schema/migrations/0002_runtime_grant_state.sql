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

DO $upgrade$
DECLARE
    app oid := current_schema()::regnamespace;
    unsafe text;
BEGIN
    -- A retained ledger digest alone cannot establish that the physical
    -- lock columns still match #111. Check all twenty before publishing v2.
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

    -- Cold installations do not have B2 grants. On upgrade read the old
    -- views before refreshing them. Only previously provisioned logins
    -- have SELECT on this schema's status view.
    IF EXISTS (SELECT FROM pg_class WHERE relnamespace = app AND relname = 'runtime_service_grants') THEN
        INSERT INTO runtime_active_grants
        SELECT g.role_name, g.object_name, g.owner_service, g.permissions, g.task,
               g.grants_checksum, g.lock_column, 1, 0
        FROM runtime_service_grants g
        JOIN pg_roles r ON r.rolname::text = g.role_name
        WHERE has_table_privilege(r.oid, 'runtime_schema_status'::regclass, 'SELECT');

        -- B2 shared logins had no explicit rows. Snapshot the objects the
        -- old projection covered, including its own views and sequences.
        INSERT INTO runtime_active_grants
        SELECT p.role_name, p.object_name, '',
               CASE WHEN p.kind = 'routine' THEN 'x'
                    WHEN p.kind = 'S' THEN 'USAGE'
                    WHEN p.kind IN ('v', 'm') THEN 's'
                    ELSE 'siud' END,
               '', (SELECT checksum FROM schema_migrations WHERE version = 1), NULL, 1, 0
        FROM runtime_object_privileges p
        WHERE (p.role_name = 'aster_runtime' OR starts_with(p.role_name, 'ones_rt_'))
          AND p.object_name NOT IN ('schema_migrations', 'runtime_active_grants')
          AND has_table_privilege(p.role_oid, 'runtime_schema_status'::regclass, 'SELECT');
    END IF;

    -- Baseline functions have PostgreSQL's default PUBLIC execute grant
    -- until the first provision. Keep the pre-provision window closed too.
    EXECUTE format('REVOKE EXECUTE ON ALL ROUTINES IN SCHEMA %I FROM PUBLIC', current_schema());
END
$upgrade$;

-- Run with psql -X -v app_schema=SCHEMA -v runtime_role=ROLE -f provision-runtime.sql
-- after migrations, as the effective migration owner. Rerun after schema changes.
-- Use a dedicated schema containing only objects owned by the Ones migration role.
\set ON_ERROR_STOP on
BEGIN;
SET LOCAL search_path = pg_catalog;
SELECT set_config('ones.provision_app_schema', :'app_schema', true) AS schema_name,
       set_config('ones.provision_runtime_role', :'runtime_role', true) AS role_name
\gset

DO $provision$
DECLARE
    target_schema text := current_setting('ones.provision_app_schema');
    target_role text := current_setting('ones.provision_runtime_role');
    runtime pg_roles%ROWTYPE;
    namespace pg_namespace%ROWTYPE;
    migrator oid := (SELECT oid FROM pg_roles WHERE rolname = current_user);
    database pg_database%ROWTYPE;
    ledger oid;
    relation record;
    routine record;
    privileges text;
    mismatch text;
    table_grant_options constant text := 'SELECT WITH GRANT OPTION, INSERT WITH GRANT OPTION, UPDATE WITH GRANT OPTION, DELETE WITH GRANT OPTION';
    column_grant_options constant text := 'SELECT WITH GRANT OPTION, INSERT WITH GRANT OPTION, UPDATE WITH GRANT OPTION';
BEGIN
    IF current_setting('server_version_num')::integer < 170000 THEN
        RAISE EXCEPTION 'Ones runtime provisioning requires PostgreSQL 17 or newer';
    END IF;
    -- Use the same transaction lock as the Ones migration runner.
    PERFORM pg_advisory_xact_lock(49464612282);

    SELECT * INTO runtime FROM pg_roles WHERE rolname::text = target_role;
    IF NOT FOUND OR NOT runtime.rolcanlogin OR runtime.rolsuper OR runtime.rolcreaterole
        OR runtime.rolcreatedb OR runtime.rolreplication OR runtime.rolbypassrls THEN
        RAISE EXCEPTION 'runtime_role must name an existing unprivileged LOGIN role';
    END IF;
    IF EXISTS (SELECT FROM pg_auth_members WHERE member = runtime.oid) THEN
        RAISE EXCEPTION 'runtime_role must have no role memberships, including SET-only memberships';
    END IF;

    SELECT * INTO namespace FROM pg_namespace WHERE nspname::text = target_schema;
    IF NOT FOUND OR target_schema = 'information_schema' OR starts_with(target_schema, 'pg_') THEN
        RAISE EXCEPTION 'app_schema must name the dedicated, migrated Ones schema';
    END IF;
    SELECT * INTO database FROM pg_database WHERE datname = current_database();
    IF runtime.oid = migrator OR runtime.oid = database.datdba OR runtime.oid = namespace.nspowner THEN
        RAISE EXCEPTION 'the runtime role must be separate from the migration, database and schema owners';
    END IF;
    IF NOT pg_has_role(migrator, namespace.nspowner, 'USAGE') THEN
        RAISE EXCEPTION 'use the effective owner of the target application schema';
    END IF;
    IF NOT has_database_privilege(runtime.oid, database.oid, 'CONNECT') THEN
        RAISE EXCEPTION 'runtime_role needs CONNECT on this database before provisioning';
    END IF;
    IF has_database_privilege(runtime.oid, database.oid, 'CREATE, CONNECT WITH GRANT OPTION, TEMPORARY WITH GRANT OPTION')
        OR has_schema_privilege(runtime.oid, namespace.oid, 'CREATE, USAGE WITH GRANT OPTION') THEN
        RAISE EXCEPTION 'runtime_role has excessive database or app_schema privileges (check existing grants and PUBLIC)';
    END IF;
    -- The default database TEMP privilege is intentionally outside the persistent schema boundary.

    SELECT oid INTO ledger FROM pg_class
    WHERE relnamespace = namespace.oid AND relname = 'schema_migrations' AND relkind = 'r' AND relowner = migrator;
    IF NOT FOUND OR NOT EXISTS (
        SELECT FROM pg_class WHERE relnamespace = namespace.oid AND relname = 'event_outbox' AND relkind = 'r' AND relowner = migrator
    ) THEN
        RAISE EXCEPTION 'use the effective migration owner and the migrated Ones schema';
    END IF;
    IF has_table_privilege(runtime.oid, ledger, 'SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER, MAINTAIN')
        OR has_any_column_privilege(runtime.oid, ledger, 'SELECT, INSERT, UPDATE, REFERENCES') THEN
        RAISE EXCEPTION 'runtime_role can access schema_migrations (check existing grants, column grants and PUBLIC)';
    END IF;
    IF (SELECT count(*) FROM pg_class WHERE relnamespace = namespace.oid AND relkind = 'v' AND relowner = migrator
        AND relname IN ('runtime_table_write_policy', 'runtime_service_grants', 'runtime_object_privileges', 'runtime_schema_status')) <> 4 THEN
        RAISE EXCEPTION 'run Ones migrations as the owner before provisioning the runtime role';
    END IF;
    -- Unknown service logins do not inherit the monolith's grants.
    EXECUTE format('SELECT role_name FROM %I.runtime_object_privileges
                    WHERE role_name = $1 AND object_name = ''runtime_schema_status'' AND kind = ''v'' AND can_select',
                   target_schema) INTO mismatch USING target_role;
    IF mismatch IS NULL THEN
        RAISE EXCEPTION 'missing migration or unknown service runtime role: %', target_role;
    END IF;

    -- A locking read needs one UPDATE privilege. Recheck the installed
    -- columns and keys before changing any ACL, even on retained databases.
    EXECUTE format($locks$
        SELECT g.object_name FROM %I.runtime_service_grants g
        LEFT JOIN pg_class c ON c.relnamespace = $1 AND c.relname::text = g.object_name AND c.relkind IN ('r', 'p')
        LEFT JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname::text = g.lock_column
            AND a.attnum > 0 AND NOT a.attisdropped AND a.attgenerated = '' AND a.attidentity = ''
        WHERE (g.permissions ~ 'l' AND g.permissions !~ 'u') <> (g.lock_column IS NOT NULL)
           OR g.lock_column IS NOT NULL AND (
               a.attnum IS NULL
               OR g.lock_column ~* 'tenant|password|passwd|secret|credential|digest|hash|token|salt|key|session|nonce|signature'
               OR g.lock_column IN ('id','user_id','member_id','tenant_id','role','digest','authorization_id','expires_at','revoked_at')
               OR NOT (
                   (g.lock_column IN ('authenticated_at','granted_at','last_seen_at','created_at','updated_at')
                       AND a.atttypid IN ('timestamp'::regtype, 'timestamptz'::regtype))
                   OR (g.lock_column = 'runtime_lock' AND a.atttypid = 'boolean'::regtype AND EXISTS (
                       SELECT FROM pg_constraint k WHERE k.conrelid = c.oid AND k.contype = 'c'
                           AND pg_get_expr(k.conbin, k.conrelid) = '(runtime_lock IS NULL)'
                   ))
               )
               OR EXISTS (SELECT FROM pg_constraint k WHERE k.conrelid = c.oid
                          AND k.contype IN ('p','u','f') AND a.attnum = ANY(k.conkey))
               OR EXISTS (SELECT FROM pg_index i WHERE i.indrelid = c.oid
                          AND i.indisunique AND a.attnum = ANY(i.indkey))
           )
        LIMIT 1
    $locks$, target_schema) INTO mismatch USING namespace.oid;
    IF mismatch IS NOT NULL THEN
        RAISE EXCEPTION 'unsafe or missing runtime lock column: %', mismatch;
    END IF;

    EXECUTE format('GRANT USAGE ON SCHEMA %I TO %I', target_schema, target_role);
    FOR relation IN EXECUTE format($relations$
        SELECT object_oid AS oid, object_name AS name, kind, owner_oid AS owner,
               can_select, can_insert, can_update, can_delete, can_use, append_only, update_column
        FROM %I.runtime_object_privileges
        WHERE role_name = $1 AND kind <> 'routine' AND object_oid <> $2
        ORDER BY object_name
    $relations$, target_schema) USING target_role, ledger
    LOOP
        IF relation.owner <> migrator OR relation.kind = 'f' THEN
            RAISE EXCEPTION 'unexpected owner or foreign relation in the application schema: %', relation.name;
        END IF;
        IF relation.kind = 'S' THEN
            IF has_sequence_privilege(runtime.oid, relation.oid, 'SELECT, UPDATE, USAGE WITH GRANT OPTION') THEN
                RAISE EXCEPTION 'runtime_role has excessive sequence privileges: %', relation.name;
            END IF;
            IF relation.can_use THEN
                EXECUTE format('GRANT USAGE ON SEQUENCE %I.%I TO %I', target_schema, relation.name, target_role);
            ELSE
                EXECUTE format('REVOKE USAGE ON SEQUENCE %I.%I FROM %I', target_schema, relation.name, target_role);
            END IF;
            CONTINUE;
        END IF;
        IF has_table_privilege(runtime.oid, relation.oid, 'TRUNCATE, REFERENCES, TRIGGER, MAINTAIN')
            OR has_any_column_privilege(runtime.oid, relation.oid, 'REFERENCES')
            OR has_table_privilege(runtime.oid, relation.oid, table_grant_options)
            OR has_any_column_privilege(runtime.oid, relation.oid, column_grant_options) THEN
            RAISE EXCEPTION 'runtime_role has excessive relation privileges: %', relation.name;
        END IF;

        IF relation.kind IN ('v', 'm') THEN
            IF has_table_privilege(runtime.oid, relation.oid, 'INSERT, UPDATE, DELETE')
                OR has_any_column_privilege(runtime.oid, relation.oid, 'INSERT, UPDATE') THEN
                RAISE EXCEPTION 'runtime_role has mutation privileges on an application view: %', relation.name;
            END IF;
        END IF;
        -- Table-level REVOKE removes corresponding column grants as well.
        EXECUTE format('REVOKE SELECT, INSERT, UPDATE, DELETE ON TABLE %I.%I FROM %I',
                       target_schema, relation.name, target_role);
        IF relation.append_only AND (has_table_privilege(runtime.oid, relation.oid, 'DELETE')
            OR has_any_column_privilege(runtime.oid, relation.oid, 'UPDATE')) THEN
            RAISE EXCEPTION 'runtime_role can still modify an append-only relation: % (check PUBLIC and other grantors)', relation.name;
        END IF;
        privileges := concat_ws(', ',
            CASE WHEN relation.can_select THEN 'SELECT' END,
            CASE WHEN relation.can_insert THEN 'INSERT' END,
            CASE WHEN relation.can_update THEN 'UPDATE' END,
            CASE WHEN relation.can_delete THEN 'DELETE' END,
            CASE WHEN relation.update_column IS NOT NULL THEN format('UPDATE (%I)', relation.update_column) END);
        IF privileges <> '' THEN
            EXECUTE format('GRANT %s ON TABLE %I.%I TO %I', privileges, target_schema, relation.name, target_role);
        END IF;
    END LOOP;

    FOR routine IN EXECUTE format($routines$
        SELECT p.oid, p.proname AS name, p.proowner AS owner, p.prosecdef AS security_definer, expected.can_execute
        FROM pg_proc p JOIN %I.runtime_object_privileges expected ON expected.object_oid = p.oid
        WHERE p.pronamespace = $1 AND expected.role_name = $2 AND expected.kind = 'routine' ORDER BY p.oid
    $routines$, target_schema) USING namespace.oid, target_role
    LOOP
        IF routine.owner <> migrator OR routine.security_definer
            OR has_function_privilege(runtime.oid, routine.oid, 'EXECUTE WITH GRANT OPTION') THEN
            RAISE EXCEPTION 'unexpected owner, security definer or grant option on application routine: %', routine.name;
        END IF;
        -- PostgreSQL grants EXECUTE to PUBLIC by default, even for trigger functions.
        EXECUTE format('REVOKE EXECUTE ON ROUTINE %I.%I(%s) FROM PUBLIC, %I', target_schema, routine.name,
                       pg_get_function_identity_arguments(routine.oid), target_role);
        IF routine.can_execute THEN
            EXECUTE format('GRANT EXECUTE ON ROUTINE %I.%I(%s) TO %I', target_schema, routine.name,
                           pg_get_function_identity_arguments(routine.oid), target_role);
        END IF;
    END LOOP;

    -- Fail atomically if PUBLIC or another grantor still confers extra rights.
    EXECUTE format('SELECT object_name FROM %I.runtime_object_privileges
                    WHERE role_name = $1 AND privileges_match IS NOT TRUE LIMIT 1', target_schema)
        INTO mismatch USING target_role;
    IF mismatch IS NOT NULL THEN
        RAISE EXCEPTION 'runtime_role privileges do not match the manifest: % (check PUBLIC and other grantors)', mismatch;
    END IF;
END
$provision$;
COMMIT;

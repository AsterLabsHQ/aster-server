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
    IF to_regclass(format('%I.runtime_table_write_policy', target_schema)) IS NULL THEN
        RAISE EXCEPTION 'initialize the Ones database baseline before provisioning the runtime role';
    END IF;

    EXECUTE format('GRANT USAGE ON SCHEMA %I TO %I', target_schema, target_role);
    FOR relation IN EXECUTE format($relations$
        SELECT c.oid, c.relname AS name, c.relkind AS kind, c.relowner AS owner,
               policy.relation_name IS NOT NULL AS append_only, policy.update_column
        FROM pg_class c
        LEFT JOIN %I.runtime_table_write_policy policy ON policy.relation_name = c.relname
        WHERE c.relnamespace = $1 AND c.relkind IN ('r', 'p', 'v', 'm', 'S', 'f') AND c.oid <> $2
        ORDER BY c.relname
    $relations$, target_schema) USING namespace.oid, ledger
    LOOP
        IF relation.owner <> migrator OR relation.kind = 'f' THEN
            RAISE EXCEPTION 'unexpected owner or foreign relation in the application schema: %', relation.name;
        END IF;
        IF relation.kind = 'S' THEN
            IF has_sequence_privilege(runtime.oid, relation.oid, 'SELECT, UPDATE, USAGE WITH GRANT OPTION') THEN
                RAISE EXCEPTION 'runtime_role has excessive sequence privileges: %', relation.name;
            END IF;
            EXECUTE format('GRANT USAGE ON SEQUENCE %I.%I TO %I', target_schema, relation.name, target_role);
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
            EXECUTE format('GRANT SELECT ON TABLE %I.%I TO %I', target_schema, relation.name, target_role);
        ELSIF relation.append_only THEN
            -- REVOKE at table level also removes corresponding column grants to this role.
            EXECUTE format('REVOKE UPDATE, DELETE ON TABLE %I.%I FROM %I', target_schema, relation.name, target_role);
            IF has_table_privilege(runtime.oid, relation.oid, 'DELETE') OR has_any_column_privilege(runtime.oid, relation.oid, 'UPDATE') THEN
                RAISE EXCEPTION 'runtime_role can still modify an append-only relation: % (check PUBLIC and other grantors)', relation.name;
            END IF;
            EXECUTE format('GRANT SELECT, INSERT ON TABLE %I.%I TO %I', target_schema, relation.name, target_role);
            IF relation.update_column IS NOT NULL THEN
                EXECUTE format('GRANT UPDATE (%I) ON TABLE %I.%I TO %I', relation.update_column, target_schema, relation.name, target_role);
            END IF;
        ELSE
            EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE %I.%I TO %I', target_schema, relation.name, target_role);
        END IF;
    END LOOP;

    FOR routine IN SELECT p.oid, p.proname AS name, p.proowner AS owner, p.prosecdef AS security_definer
        FROM pg_proc p WHERE p.pronamespace = namespace.oid ORDER BY p.oid
    LOOP
        IF routine.owner <> migrator OR routine.security_definer
            OR has_function_privilege(runtime.oid, routine.oid, 'EXECUTE WITH GRANT OPTION') THEN
            RAISE EXCEPTION 'unexpected owner, security definer or grant option on application routine: %', routine.name;
        END IF;
        EXECUTE format('GRANT EXECUTE ON ROUTINE %I.%I(%s) TO %I', target_schema, routine.name,
            pg_get_function_identity_arguments(routine.oid), target_role);
    END LOOP;
END
$provision$;
COMMIT;

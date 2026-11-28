-- The migration owner exposes applied names through a read-only view. The
-- ledger remains private, and CURRENT_USER still denotes the invoking role.
CREATE VIEW runtime_schema_status WITH (security_barrier = true, security_invoker = false) AS
WITH ledger AS (
    SELECT COALESCE(pg_catalog.array_agg(name ORDER BY name COLLATE pg_catalog."C"), ARRAY[]::text[]) AS migrations,
           (pg_catalog.array_agg(DISTINCT tableoid))[1] AS relation_oid
    FROM schema_migrations
), app_schema AS (
    SELECT namespace.oid
    FROM ledger
    JOIN pg_catalog.pg_class relation ON relation.oid = ledger.relation_oid
    JOIN pg_catalog.pg_namespace namespace ON namespace.oid = relation.relnamespace
    WHERE namespace.nspname = CURRENT_SCHEMA
)
SELECT ledger.migrations,
       EXISTS (
           SELECT FROM app_schema
           WHERE NOT EXISTS (
               SELECT FROM pg_catalog.pg_class relation
               WHERE relation.relnamespace = app_schema.oid AND relation.oid <> ledger.relation_oid
               AND relation.relkind IN ('r', 'p', 'v', 'm', 'S', 'f')
               AND (
                   pg_catalog.to_regclass(pg_catalog.format('%I', relation.relname))::pg_catalog.oid IS DISTINCT FROM relation.oid
                   OR NOT CASE
                       WHEN relation.relkind IN ('v', 'm') THEN
                           pg_catalog.has_table_privilege(CURRENT_USER, relation.oid, 'SELECT')
                       WHEN relation.relkind = 'S' THEN
                           pg_catalog.has_sequence_privilege(CURRENT_USER, relation.oid, 'USAGE')
                       WHEN relation.relkind = 'f' THEN false
                       WHEN relation.relname = 'event_outbox' THEN
                           pg_catalog.has_table_privilege(CURRENT_USER, relation.oid, 'SELECT')
                           AND pg_catalog.has_table_privilege(CURRENT_USER, relation.oid, 'INSERT')
                           AND EXISTS (
                               SELECT FROM pg_catalog.pg_attribute attribute
                               WHERE attribute.attrelid = relation.oid AND attribute.attname = 'cross_space_authorizations_captured'
                               AND NOT attribute.attisdropped
                               AND pg_catalog.has_column_privilege(CURRENT_USER, relation.oid, attribute.attnum, 'UPDATE')
                           )
                       -- Keep the append-only table list aligned with deploy/postgres/provision-runtime.sql.
                       WHEN relation.relname IN (
                           'application_management_audit', 'audit_events', 'space_config_audit_events', 'space_config_outbox',
                           'tenant_permission_group_events', 'tenant_organization_directory_events', 'tenant_planning_team_events'
                       ) THEN
                           pg_catalog.has_table_privilege(CURRENT_USER, relation.oid, 'SELECT')
                           AND pg_catalog.has_table_privilege(CURRENT_USER, relation.oid, 'INSERT')
                       ELSE
                           pg_catalog.has_table_privilege(CURRENT_USER, relation.oid, 'SELECT')
                           AND pg_catalog.has_table_privilege(CURRENT_USER, relation.oid, 'INSERT')
                           AND pg_catalog.has_table_privilege(CURRENT_USER, relation.oid, 'UPDATE')
                           AND pg_catalog.has_table_privilege(CURRENT_USER, relation.oid, 'DELETE')
                   END
               )
           ) AND NOT EXISTS (
               SELECT FROM pg_catalog.pg_proc routine
               WHERE routine.pronamespace = app_schema.oid
               AND (NOT pg_catalog.pg_function_is_visible(routine.oid)
                   OR NOT pg_catalog.has_function_privilege(CURRENT_USER, routine.oid, 'EXECUTE'))
           )
       ) AS privileges_ready
FROM ledger;

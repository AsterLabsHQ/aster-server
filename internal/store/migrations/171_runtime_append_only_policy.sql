-- Retain published calendars even if a tenant is unintentionally hard-deleted.
ALTER TABLE tenant_work_calendar_revisions
    DROP CONSTRAINT tenant_work_calendar_revisions_tenant_id_fkey,
    ADD CONSTRAINT tenant_work_calendar_revisions_tenant_id_fkey
        FOREIGN KEY (tenant_id) REFERENCES tenants (id);

CREATE VIEW runtime_table_write_policy AS
SELECT relation_name, update_column
FROM (VALUES
    ('application_management_audit'::name, NULL::name),
    ('audit_events', NULL),
    ('automation_rule_revisions', NULL),
    ('event_outbox', 'cross_space_authorizations_captured'),
    ('project_config_revisions', NULL),
    ('project_definition_releases', NULL),
    ('project_record_flows', NULL),
    ('project_template_revisions', NULL),
    ('space_config_audit_events', NULL),
    ('space_config_outbox', NULL),
    ('space_config_releases', NULL),
    ('tenant_organization_directory_events', NULL),
    ('tenant_permission_group_events', NULL),
    ('tenant_planning_team_events', NULL),
    ('tenant_work_calendar_revisions', NULL)
) AS policy(relation_name, update_column);

CREATE OR REPLACE VIEW runtime_schema_status WITH (security_barrier = true, security_invoker = false) AS
WITH ledger AS (
    SELECT COALESCE(pg_catalog.array_agg(name ORDER BY name COLLATE pg_catalog."C"), ARRAY[]::text[]) AS migrations,
           (pg_catalog.array_agg(DISTINCT tableoid))[1] AS relation_oid
    FROM schema_migrations
), app_schema AS (
    SELECT namespace.oid, relation.relowner
    FROM ledger
    JOIN pg_catalog.pg_class relation ON relation.oid = ledger.relation_oid
    JOIN pg_catalog.pg_namespace namespace ON namespace.oid = relation.relnamespace
    WHERE namespace.nspname = CURRENT_SCHEMA
)
SELECT ledger.migrations,
       EXISTS (
           SELECT FROM app_schema
           WHERE (pg_catalog.pg_get_userbyid(app_schema.relowner) = CURRENT_USER OR NOT EXISTS (
               SELECT FROM pg_catalog.pg_auth_members membership
               JOIN pg_catalog.pg_roles runtime ON runtime.oid = membership.member
               WHERE runtime.rolname = CURRENT_USER
           )) AND NOT EXISTS (
               SELECT FROM runtime_table_write_policy policy
               WHERE NOT EXISTS (
                   SELECT FROM pg_catalog.pg_class relation
                   WHERE relation.relnamespace = app_schema.oid AND relation.relname = policy.relation_name
                   AND relation.relkind IN ('r', 'p')
               )
           ) AND NOT EXISTS (
               SELECT FROM pg_catalog.pg_class relation
               LEFT JOIN runtime_table_write_policy policy ON policy.relation_name = relation.relname
               WHERE relation.relnamespace = app_schema.oid AND relation.oid <> ledger.relation_oid
               AND relation.relkind IN ('r', 'p', 'v', 'm', 'S', 'f')
               AND (
                   relation.relowner <> app_schema.relowner
                   OR pg_catalog.to_regclass(pg_catalog.format('%I', relation.relname))::pg_catalog.oid IS DISTINCT FROM relation.oid
                   OR NOT CASE
                       WHEN relation.relkind IN ('v', 'm') THEN
                           pg_catalog.has_table_privilege(CURRENT_USER, relation.oid, 'SELECT')
                       WHEN relation.relkind = 'S' THEN
                           pg_catalog.has_sequence_privilege(CURRENT_USER, relation.oid, 'USAGE')
                       WHEN relation.relkind = 'f' THEN false
                       WHEN policy.relation_name IS NOT NULL THEN
                           pg_catalog.has_table_privilege(CURRENT_USER, relation.oid, 'SELECT')
                           AND pg_catalog.has_table_privilege(CURRENT_USER, relation.oid, 'INSERT')
                           AND (policy.update_column IS NULL OR EXISTS (
                               SELECT FROM pg_catalog.pg_attribute attribute
                               WHERE attribute.attrelid = relation.oid AND attribute.attnum > 0 AND NOT attribute.attisdropped
                               AND attribute.attname = policy.update_column
                               AND pg_catalog.has_column_privilege(CURRENT_USER, relation.oid, attribute.attnum, 'UPDATE')
                           ))
                           -- The migration owner can run local development and maintenance.
                           AND (pg_catalog.pg_get_userbyid(app_schema.relowner) = CURRENT_USER OR (
                               NOT pg_catalog.has_table_privilege(CURRENT_USER, relation.oid,
                                   'UPDATE, DELETE, TRUNCATE, TRIGGER, MAINTAIN, SELECT WITH GRANT OPTION, INSERT WITH GRANT OPTION')
                               AND NOT pg_catalog.has_any_column_privilege(CURRENT_USER, relation.oid,
                                   'SELECT WITH GRANT OPTION, INSERT WITH GRANT OPTION, UPDATE WITH GRANT OPTION')
                               AND NOT EXISTS (
                                   SELECT FROM pg_catalog.pg_attribute attribute
                                   WHERE attribute.attrelid = relation.oid AND attribute.attnum > 0 AND NOT attribute.attisdropped
                                   AND attribute.attname IS DISTINCT FROM policy.update_column
                                   AND pg_catalog.has_column_privilege(CURRENT_USER, relation.oid, attribute.attnum, 'UPDATE')
                               )
                           ))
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

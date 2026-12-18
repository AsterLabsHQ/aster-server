-- Provision and startup share the catalog and append-only rules. Always
-- project both manifests independently, including missing and unlisted
-- objects. Bind the application namespace via the ledger even when psql
-- provisions a role with only pg_catalog in its search path.
CREATE OR REPLACE VIEW runtime_grant_projection AS
WITH app AS (
    SELECT relnamespace FROM pg_class
    WHERE oid = (SELECT tableoid FROM schema_migrations LIMIT 1)
), objects AS (
    SELECT c.oid AS object_oid, c.relname::text AS object_name, c.relkind::text AS kind,
           c.relowner AS owner_oid, false AS security_definer
    FROM pg_class c JOIN app ON c.relnamespace = app.relnamespace
    WHERE c.relkind IN ('r', 'p', 'v', 'm', 'S', 'f')
    UNION ALL
    SELECT p.oid, p.proname || '(' || oidvectortypes(p.proargtypes) || ')',
           'routine', p.proowner, p.prosecdef
    FROM pg_proc p JOIN app ON p.pronamespace = app.relnamespace
), manifests AS (
    SELECT true AS active, role_name, object_name, permissions, lock_column FROM runtime_active_grants
    UNION ALL
    SELECT false, role_name, object_name, permissions, lock_column FROM runtime_service_grants_desired
), requested AS (
    -- Keep missing objects and unlisted objects alike. The former must fail
    -- readiness, the latter must have no privileges for a service account.
    SELECT active, role_name, object_name, role_oid, object_oid, kind, owner_oid, security_definer, g.lock_column,
           CASE WHEN object_name IN ('schema_migrations', 'runtime_active_grants') THEN ''
                ELSE coalesce(g.permissions, '') END AS rights
    FROM (
        SELECT m.active, r.rolname::text AS role_name, r.oid AS role_oid, o.*
        FROM pg_roles r CROSS JOIN objects o CROSS JOIN (VALUES (true), (false)) m(active)
    ) catalog FULL JOIN manifests g USING (active, role_name, object_name)
)
SELECT r.active, r.role_name, r.role_oid, r.object_name, r.object_oid, r.kind, r.owner_oid, r.security_definer,
       policy.relation_name IS NOT NULL AS append_only,
       r.rights LIKE '%s%' AS can_select,
       r.rights LIKE '%i%' AS can_insert,
       r.rights LIKE '%u%' AND policy.relation_name IS NULL AS can_update,
       r.rights LIKE '%d%' AND policy.relation_name IS NULL AS can_delete,
       r.rights = 'USAGE' AS can_use,
       r.rights = 'x' AS can_execute,
       CASE WHEN r.rights ~ '[ul]' AND policy.relation_name IS NOT NULL THEN policy.update_column
            WHEN r.rights LIKE '%l%' AND r.rights NOT LIKE '%u%' THEN r.lock_column::name
       END AS update_column
FROM requested r
LEFT JOIN runtime_table_write_policy policy ON policy.relation_name::text = r.object_name;

-- Preserve the exact B2 column order and view ACL. Only the installed
-- manifest participates in readiness, even during a rolling provision.
CREATE OR REPLACE VIEW runtime_object_privileges AS
SELECT role_name, role_oid, object_name, object_oid, kind, owner_oid, security_definer,
       append_only, can_select, can_insert, can_update, can_delete, can_use, can_execute, update_column,
    CASE WHEN object_oid IS NULL OR kind = 'f' OR security_definer THEN false
         WHEN role_oid = owner_oid THEN true
         WHEN kind = 'routine' THEN
             has_function_privilege(role_oid, object_oid, 'EXECUTE') = can_execute
             AND NOT has_function_privilege(role_oid, object_oid, 'EXECUTE WITH GRANT OPTION')
         WHEN kind = 'S' THEN
             has_sequence_privilege(role_oid, object_oid, 'USAGE') = can_use
             AND NOT has_sequence_privilege(role_oid, object_oid, 'SELECT, UPDATE, USAGE WITH GRANT OPTION')
         ELSE
             has_table_privilege(role_oid, object_oid, 'SELECT') = can_select
             AND has_table_privilege(role_oid, object_oid, 'INSERT') = can_insert
             AND has_table_privilege(role_oid, object_oid, 'UPDATE') = can_update
             AND has_table_privilege(role_oid, object_oid, 'DELETE') = can_delete
             AND NOT has_table_privilege(role_oid, object_oid, 'TRUNCATE, REFERENCES, TRIGGER, MAINTAIN')
             AND NOT has_table_privilege(role_oid, object_oid,
                 'SELECT WITH GRANT OPTION, INSERT WITH GRANT OPTION, UPDATE WITH GRANT OPTION, DELETE WITH GRANT OPTION')
             AND NOT has_any_column_privilege(role_oid, object_oid,
                 'REFERENCES, SELECT WITH GRANT OPTION, INSERT WITH GRANT OPTION, UPDATE WITH GRANT OPTION')
             AND has_any_column_privilege(role_oid, object_oid, 'SELECT') = can_select
             AND has_any_column_privilege(role_oid, object_oid, 'INSERT') = can_insert
             AND CASE WHEN update_column IS NULL THEN
                     has_any_column_privilege(role_oid, object_oid, 'UPDATE') = can_update
                 ELSE EXISTS (
                         SELECT FROM pg_attribute
                         WHERE attrelid = object_oid AND attnum > 0 AND NOT attisdropped
                           AND attname = update_column
                           AND has_column_privilege(role_oid, object_oid, attnum, 'UPDATE')
                     )
                     AND NOT EXISTS (
                         SELECT FROM pg_attribute
                         WHERE attrelid = object_oid AND attnum > 0 AND NOT attisdropped
                           AND attname <> update_column
                           AND has_column_privilege(role_oid, object_oid, attnum, 'UPDATE')
                     )
                 END
    END AS privileges_match
FROM runtime_grant_projection e
WHERE active;

CREATE OR REPLACE VIEW runtime_schema_status WITH (security_barrier=true, security_invoker=false) AS
WITH ledger AS (
    SELECT (array_agg(DISTINCT tableoid))[1] AS relation_oid, NULL::text AS baseline_checksum,
           jsonb_agg(jsonb_build_object('version', version, 'name', name, 'checksum', checksum)
                     ORDER BY version) FILTER (WHERE state = 'applied') AS migrations,
           max(min_compatible_version) AS min_compatible_version
    FROM schema_migrations
)
SELECT baseline_checksum,
       EXISTS (
           SELECT FROM pg_class l
           JOIN pg_namespace n ON n.oid = l.relnamespace
           JOIN pg_database d ON d.datname = current_database()
           JOIN pg_roles r ON r.rolname = current_user
           WHERE l.oid = ledger.relation_oid AND n.nspname = current_schema
             AND CASE WHEN l.relowner = r.oid THEN
                 r.rolname <> 'aster_runtime' AND NOT starts_with(r.rolname, 'ones_rt_')
                 AND NOT EXISTS (SELECT FROM runtime_active_grants g WHERE g.role_name = r.rolname::text)
             ELSE
                 r.rolcanlogin AND NOT (r.rolsuper OR r.rolcreaterole OR r.rolcreatedb OR r.rolreplication OR r.rolbypassrls)
                 AND r.oid NOT IN (d.datdba, n.nspowner)
                 AND NOT EXISTS (SELECT FROM pg_auth_members WHERE member = r.oid)
                 AND has_database_privilege(r.oid, d.oid, 'CONNECT')
                 AND NOT has_database_privilege(r.oid, d.oid, 'CREATE, CONNECT WITH GRANT OPTION, TEMPORARY WITH GRANT OPTION')
                 AND NOT has_schema_privilege(r.oid, n.oid, 'CREATE, USAGE WITH GRANT OPTION')
             END
             AND NOT EXISTS (
                 SELECT FROM runtime_table_write_policy policy
                 WHERE NOT EXISTS (
                     SELECT FROM pg_class c WHERE c.relnamespace = n.oid
                       AND c.relname = policy.relation_name AND c.relkind IN ('r', 'p')
                 )
             )
             AND NOT EXISTS (
                 SELECT FROM runtime_object_privileges p WHERE p.role_name = current_user::text
                   AND (p.privileges_match IS NOT TRUE OR p.owner_oid <> l.relowner OR
                       CASE WHEN p.kind = 'routine' THEN NOT pg_function_is_visible(p.object_oid)
                            ELSE to_regclass(format('%I', p.object_name))::oid IS DISTINCT FROM p.object_oid END)
             )
       ) AS privileges_ready,
       installed.digest AS role_grants_checksum,
       ledger.migrations, ledger.min_compatible_version,
       installed.grants_version, installed.min_compatible_grants_version,
       (SELECT max(grants_version) FROM runtime_service_grants_desired
        WHERE role_name = current_user::text) AS desired_grants_version,
       installed.active_grants
FROM ledger
CROSS JOIN (
    SELECT
       -- A lock-only grant without its column would otherwise look
       -- like a matching absence of UPDATE, even for a new role.
       CASE WHEN count(*) = count(role_grants_checksum) AND count(DISTINCT role_grants_checksum) = 1
                 AND count(*) = count(DISTINCT object_name)
                 AND bool_and(permissions IS NOT NULL AND
                     CASE WHEN permissions LIKE '%l%' AND permissions NOT LIKE '%u%'
                          THEN lock_column IS NOT DISTINCT FROM 'runtime_lock'
                          ELSE lock_column IS NULL END)
            THEN max(role_grants_checksum) END AS digest,
       CASE WHEN count(*) = count(grants_version) AND count(DISTINCT grants_version) = 1
            THEN max(grants_version) END AS grants_version,
       CASE WHEN count(*) = count(min_compatible_grants_version) AND count(DISTINCT min_compatible_grants_version) = 1
            THEN max(min_compatible_grants_version) END AS min_compatible_grants_version,
       jsonb_agg(jsonb_build_object('object', object_name, 'permissions', permissions,
                                    'lock_column', lock_column)) AS active_grants
    FROM runtime_active_grants WHERE role_name = current_user::text
) installed;

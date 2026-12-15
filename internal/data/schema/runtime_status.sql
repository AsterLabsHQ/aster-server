-- Both deployment and startup use the same projection of the manifest onto
-- the installed catalog. Bind the namespace via the ledger, even when psql
-- provisions a role with only pg_catalog in its search path.
CREATE OR REPLACE VIEW runtime_object_privileges AS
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
), requested AS (
    -- Keep missing objects and unlisted objects alike. The former must fail
    -- readiness, the latter must have no privileges for a service account.
    SELECT role_name, object_name, role_oid, object_oid, kind, owner_oid, security_definer,
           CASE WHEN object_name = 'schema_migrations' THEN ''
                -- Only the monolith and the legacy ones_rt_ test roles
                -- receive full runtime access. Unknown logins get no grants.
                WHEN role_name <> 'aster_runtime' AND NOT starts_with(role_name, 'ones_rt_')
                    THEN coalesce(g.permissions, '')
                WHEN kind = 'routine' THEN 'x'
                WHEN kind = 'S' THEN 'USAGE'
                WHEN kind IN ('v', 'm') THEN 's'
                ELSE 'siud' END AS rights
    FROM (
        SELECT r.rolname::text AS role_name, r.oid AS role_oid, o.*
        FROM pg_roles r CROSS JOIN objects o
    ) catalog FULL JOIN runtime_service_grants g USING (role_name, object_name)
), expected AS (
    SELECT r.role_name, r.role_oid, r.object_name, r.object_oid, r.kind, r.owner_oid, r.security_definer,
           policy.relation_name IS NOT NULL AS append_only,
           r.rights LIKE '%s%' AS can_select,
           r.rights LIKE '%i%' AS can_insert,
           r.rights LIKE '%u%' AND policy.relation_name IS NULL AS can_update,
           r.rights LIKE '%d%' AND policy.relation_name IS NULL AS can_delete,
           r.rights = 'USAGE' AS can_use,
           r.rights = 'x' AS can_execute,
           CASE WHEN r.rights ~ '[ul]' AND policy.relation_name IS NOT NULL THEN policy.update_column
                WHEN r.rights LIKE '%l%' AND r.rights NOT LIKE '%u%' THEN (
                    -- A locking read needs UPDATE on just one column.
                    SELECT attname FROM pg_attribute
                    WHERE attrelid = r.object_oid AND attnum > 0 AND NOT attisdropped
                    ORDER BY attnum LIMIT 1
                ) END AS update_column
    FROM requested r
    LEFT JOIN runtime_table_write_policy policy ON policy.relation_name::text = r.object_name
)
SELECT e.*,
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
                 ELSE has_column_privilege(role_oid, object_oid, update_column, 'UPDATE')
                     AND NOT EXISTS (
                         SELECT FROM pg_attribute
                         WHERE attrelid = object_oid AND attnum > 0 AND NOT attisdropped
                           AND attname <> update_column
                           AND has_column_privilege(role_oid, object_oid, attnum, 'UPDATE')
                     )
                 END
    END AS privileges_match
FROM expected e;

CREATE OR REPLACE VIEW runtime_schema_status WITH (security_barrier=true, security_invoker=false) AS
WITH ledger AS (
    SELECT CASE WHEN count(*) = 1 THEN max(checksum) FILTER (WHERE name = '0001_baseline.sql') END AS baseline_checksum,
           (array_agg(DISTINCT tableoid))[1] AS relation_oid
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
                 AND NOT EXISTS (SELECT FROM runtime_service_grants g WHERE g.role_name = r.rolname::text)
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
       -- dd2d2ad4 clients compare the old global value. Expose it only
       -- while this login still has its original permission set. Freeze
       -- these reference digests independently of future regeneration.
       CASE WHEN current_user = 'aster_runtime' OR starts_with(current_user::text, 'ones_rt_')
                 OR installed.digest = CASE current_user::text
                     WHEN 'aster_identity_runtime' THEN 'cbd18427d621657dc09df953e91e2b4699a7b6f645cfbaadf42ddfef6ecb5ffd'
                     WHEN 'aster_insights_runtime' THEN '290417026dcb4c4d1ec4448097c8cfb859972bb38116238af56453aaa7f40bf4'
                     WHEN 'aster_planning_runtime' THEN '9220a58b15b8df9c08a27b3f86906ed4d910ff4c0c68ee0e895511b95cb1421b'
                     WHEN 'aster_project_runtime' THEN '7d7dd414164c96ce6a51b755eaa0be16c1f102f7701cda1cbb6cd6ccb9f2e366'
                     WHEN 'aster_workitem_runtime' THEN '0edafcb7bfb067c0c9228ece249841226868b6076686d230a181d9fe63ee1ab9'
                 END
            THEN '7e34ced21cb958509f85f51ae67c6621e5c0a53047acbbebcee50f239eefe056'::text END AS grants_checksum,
       installed.digest AS role_grants_checksum
FROM ledger
CROSS JOIN (
    SELECT max(grants_checksum) AS digest
    FROM runtime_service_grants WHERE role_name = current_user::text
) installed;

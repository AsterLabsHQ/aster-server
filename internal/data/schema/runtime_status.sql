-- Anchor the catalog scan to this view's ledger even when the provisioner
-- sets search_path to pg_catalog. Include logins before they exist, so the
-- installer can validate lock columns before granting any privileges.
CREATE OR REPLACE VIEW runtime_grant_projection AS
WITH app AS (
    SELECT relnamespace, relowner FROM pg_class
    WHERE oid = (SELECT tableoid FROM schema_migrations LIMIT 1)
), objects AS (
    SELECT c.oid AS object_oid, c.relname::text AS object_name, c.relkind::text AS kind,
           c.relowner AS owner_oid, false AS security_definer,
           EXISTS (SELECT FROM aclexplode(c.relacl) WHERE grantee = 0)
           OR EXISTS (SELECT FROM pg_attribute a CROSS JOIN LATERAL aclexplode(a.attacl) acl
                      WHERE a.attrelid = c.oid AND NOT a.attisdropped AND acl.grantee = 0) AS public_access
    FROM pg_class c JOIN app ON c.relnamespace = app.relnamespace
    WHERE c.relkind IN ('r', 'p', 'v', 'm', 'S', 'f')
    UNION ALL
    SELECT p.oid, p.proname || '(' || oidvectortypes(p.proargtypes) || ')',
           'routine', p.proowner, p.prosecdef,
           EXISTS (SELECT FROM aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) WHERE grantee = 0)
    FROM pg_proc p JOIN app ON p.pronamespace = app.relnamespace
), accounts AS (
    SELECT role_name FROM runtime_service_grants
    UNION SELECT pg_get_userbyid(relowner)::text COLLATE "default" FROM app
), requested AS (
    -- Missing named objects must fail. Unlisted objects must have no rights.
    SELECT role_name, object_name, object_oid, kind, owner_oid, security_definer, public_access,
           g.lock_column, coalesce(g.permissions, '') AS rights
    FROM (SELECT a.role_name, o.* FROM accounts a CROSS JOIN objects o) catalog
    FULL JOIN runtime_service_grants g USING (role_name, object_name)
)
SELECT r.role_name, login.oid AS role_oid, r.object_name, r.object_oid, r.kind, r.owner_oid,
       r.security_definer, r.public_access, policy.relation_name IS NOT NULL AS append_only,
       CASE WHEN r.object_name = 'event_outbox' THEN policy.update_column = 'cross_space_authorizations_captured'
            WHEN r.object_name IN ('audit_events', 'message_outbox') THEN policy.relation_name IS NOT NULL AND policy.update_column IS NULL
            ELSE policy.update_column IS NULL END AS policy_valid,
       r.rights LIKE '%s%' AS can_select,
       r.rights LIKE '%i%' AS can_insert,
       r.rights LIKE '%u%' AND policy.relation_name IS NULL AS can_update,
       r.rights LIKE '%d%' AND policy.relation_name IS NULL AS can_delete,
       r.rights = 'USAGE' AS can_use,
       r.rights = 'x' AS can_execute,
       CASE WHEN r.rights ~ '[ul]' AND r.object_name = 'event_outbox'
                      AND policy.update_column = 'cross_space_authorizations_captured' THEN policy.update_column
            WHEN policy.relation_name IS NULL AND r.rights LIKE '%l%' AND r.rights NOT LIKE '%u%'
                 THEN r.lock_column::name
       END AS update_column,
       CASE WHEN r.rights LIKE '%l%' AND r.rights NOT LIKE '%u%' THEN
           r.kind = 'r' AND r.lock_column = 'runtime_lock' AND policy.relation_name IS NULL
           AND EXISTS (
               SELECT FROM pg_attribute a
               WHERE a.attrelid = r.object_oid AND a.attname = 'runtime_lock'
                 AND a.attnum > 0 AND NOT a.attisdropped AND a.atttypid = 'boolean'::regtype
                 AND NOT a.attnotnull AND NOT a.atthasdef AND a.attgenerated = '' AND a.attidentity = ''
                 AND EXISTS (SELECT FROM pg_constraint k WHERE k.conrelid = a.attrelid AND k.contype = 'c'
                             AND k.convalidated AND pg_get_expr(k.conbin, k.conrelid) = '(runtime_lock IS NULL)')
                 AND NOT EXISTS (SELECT FROM pg_constraint k WHERE k.conrelid = a.attrelid
                                 AND k.contype IN ('p','u','f') AND a.attnum = ANY(k.conkey))
                 AND NOT EXISTS (SELECT FROM pg_index i WHERE i.indrelid = a.attrelid
                                 AND i.indisunique AND a.attnum = ANY(i.indkey))
           )
       ELSE r.lock_column IS NULL END AS lock_valid
FROM requested r
LEFT JOIN pg_roles login ON login.rolname::text = r.role_name
LEFT JOIN runtime_table_write_policy policy ON policy.relation_name::text = r.object_name;

CREATE OR REPLACE VIEW runtime_object_privileges AS
SELECT role_name, role_oid, object_name, object_oid, kind, owner_oid, security_definer,
       append_only, can_select, can_insert, can_update, can_delete, can_use, can_execute, update_column,
    CASE WHEN object_oid IS NULL OR role_oid IS NULL OR kind = 'f' OR security_definer
              OR public_access OR lock_valid IS NOT TRUE OR policy_valid IS NOT TRUE THEN false
         WHEN object_name IN ('schema_migrations', 'runtime_grant_checksums')
              AND (can_select OR can_insert OR can_update OR can_delete OR update_column IS NOT NULL) THEN false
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
FROM runtime_grant_projection;

CREATE OR REPLACE VIEW runtime_schema_status WITH (security_barrier=true, security_invoker=false) AS
WITH ledger AS (
    SELECT (array_agg(DISTINCT tableoid))[1] AS relation_oid,
           CASE WHEN count(*) = 1 THEN max(name) END AS baseline_name,
           CASE WHEN count(*) = 1 THEN max(checksum) END AS baseline_checksum
    FROM schema_migrations
), manifest AS (
    SELECT CASE WHEN count(*) = count(role_grants_checksum)
                     AND count(DISTINCT role_grants_checksum) = 1
                     AND count(*) = count(DISTINCT object_name)
                     AND bool_and(permissions IS NOT NULL)
                THEN max(role_grants_checksum) END AS checksum,
           jsonb_agg(jsonb_build_object('object', object_name, 'permissions', permissions,
                      'lock_column', lock_column) ORDER BY object_name COLLATE "C") AS grants
    FROM runtime_service_grants WHERE role_name = current_user::text
)
SELECT EXISTS (
           SELECT FROM pg_class l
           JOIN pg_namespace n ON n.oid = l.relnamespace
           JOIN pg_database d ON d.datname = current_database()
           JOIN pg_roles r ON r.rolname = current_user
           WHERE l.oid = ledger.relation_oid AND n.nspname = current_schema
             AND CASE WHEN l.relowner = r.oid THEN
                 r.rolname <> 'aster_runtime' AND NOT starts_with(r.rolname, 'ones_rt_')
                 AND manifest.checksum IS NULL AND installed.role_name IS NULL
             ELSE
                 manifest.checksum = installed.checksum
                 AND has_schema_privilege(r.oid, n.oid, 'USAGE')
                 AND r.rolcanlogin AND NOT (r.rolsuper OR r.rolcreaterole OR r.rolcreatedb OR r.rolreplication OR r.rolbypassrls)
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
       ledger.baseline_name, ledger.baseline_checksum,
       CASE WHEN installed.checksum = manifest.checksum THEN installed.checksum END AS role_grants_checksum,
       manifest.grants
FROM ledger CROSS JOIN manifest
LEFT JOIN runtime_grant_checksums installed ON installed.role_name = current_user::text;

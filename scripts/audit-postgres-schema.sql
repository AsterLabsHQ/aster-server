-- Catalog-only snapshot. Run with psql -X -f scripts/audit-postgres-schema.sql.
-- Pass -v audit_schema=<schema> to inspect a non-public application schema.
\set ON_ERROR_STOP on
\set QUIET 1
\pset format unaligned
\pset tuples_only on
\if :{?audit_schema}
\else
\set audit_schema public
\endif

BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
SET LOCAL search_path = pg_catalog;

SELECT to_regclass(format('%I.schema_migrations', :'audit_schema')) IS NOT NULL AS audit_has_migrations \gset
\if :audit_has_migrations
SELECT COALESCE(jsonb_agg(name ORDER BY name), '[]'::jsonb) AS audit_migrations,
       COALESCE(jsonb_object_agg(name, checksum), '{}'::jsonb) AS audit_migration_checksums,
       COALESCE(jsonb_agg(to_jsonb(m) - 'applied_at' ORDER BY name), '[]'::jsonb) AS audit_ledger
FROM :"audit_schema".schema_migrations m \gset
\else
\set audit_migrations []
\set audit_migration_checksums {}
\set audit_ledger []
\endif

WITH relations AS (
    SELECT c.oid, c.relname, c.relkind, c.relrowsecurity, c.relforcerowsecurity, c.reloptions,
           c.relowner, c.relacl
    FROM pg_class c
    JOIN pg_namespace n ON n.oid = c.relnamespace
    WHERE n.nspname = :'audit_schema' AND c.relkind IN ('r', 'p', 'f', 'm', 'v')
), table_catalog AS (
    SELECT r.relname, jsonb_build_object(
        'name', r.relname,
        'owner', pg_get_userbyid(r.relowner),
        'acl', to_jsonb(r.relacl),
        'kind', CASE r.relkind WHEN 'r' THEN 'table' WHEN 'p' THEN 'partitioned_table' ELSE 'foreign_table' END,
        'rowSecurity', r.relrowsecurity,
        'forceRowSecurity', r.relforcerowsecurity,
        'policies', COALESCE((
            SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object(
                'name', policy.polname, 'command', policy.polcmd, 'permissive', policy.polpermissive,
                'roles', ARRAY(
                    SELECT CASE WHEN role.oid = 0 THEN 'PUBLIC' ELSE pg_get_userbyid(role.oid) END
                    FROM unnest(policy.polroles) role(oid) ORDER BY 1
                ),
                'using', pg_get_expr(policy.polqual, policy.polrelid),
                'withCheck', pg_get_expr(policy.polwithcheck, policy.polrelid)
            )) ORDER BY policy.polname)
            FROM pg_policy policy WHERE policy.polrelid = r.oid
        ), '[]'::jsonb),
        'columns', COALESCE((
            SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object(
                'name', a.attname, 'type', format_type(a.atttypid, a.atttypmod),
                'acl', to_jsonb(a.attacl),
                'notNull', a.attnotnull, 'default', pg_get_expr(d.adbin, d.adrelid),
                'identity', NULLIF(a.attidentity, ''), 'generated', NULLIF(a.attgenerated, ''),
                'collation', CASE WHEN a.attcollation <> t.typcollation THEN a.attcollation::regcollation::text END
            )) ORDER BY a.attnum)
            FROM pg_attribute a
            JOIN pg_type t ON t.oid = a.atttypid
            LEFT JOIN pg_attrdef d ON (d.adrelid, d.adnum) = (a.attrelid, a.attnum)
            WHERE a.attrelid = r.oid AND a.attnum > 0 AND NOT a.attisdropped
        ), '[]'::jsonb),
        'constraints', COALESCE((
            SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object(
                'name', k.conname, 'kind', k.contype, 'validated', k.convalidated,
                'definition', pg_get_constraintdef(k.oid),
                'columns', ARRAY(
                    SELECT a.attname FROM unnest(k.conkey) WITH ORDINALITY key(attnum, ordinal)
                    JOIN pg_attribute a ON (a.attrelid, a.attnum) = (k.conrelid, key.attnum)
                    ORDER BY key.ordinal
                ),
                'referencedSchema', target_ns.nspname, 'referencedTable', target.relname,
                'referencedColumns', CASE WHEN k.contype = 'f' THEN ARRAY(
                    SELECT a.attname FROM unnest(k.confkey) WITH ORDINALITY key(attnum, ordinal)
                    JOIN pg_attribute a ON (a.attrelid, a.attnum) = (k.confrelid, key.attnum)
                    ORDER BY key.ordinal
                ) END
            )) ORDER BY k.contype, k.conname)
            FROM pg_constraint k
            LEFT JOIN pg_class target ON target.oid = k.confrelid
            LEFT JOIN pg_namespace target_ns ON target_ns.oid = target.relnamespace
            WHERE k.conrelid = r.oid
        ), '[]'::jsonb),
        'indexes', COALESCE((
            SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object(
                'name', idx.relname, 'method', access_method.amname,
                'unique', i.indisunique, 'primary', i.indisprimary,
                'valid', i.indisvalid, 'ready', i.indisready,
                'definition', pg_get_indexdef(i.indexrelid), 'predicate', pg_get_expr(i.indpred, i.indrelid),
                'keyColumns', ARRAY(
                    SELECT a.attname FROM unnest(i.indkey) WITH ORDINALITY key(attnum, ordinal)
                    LEFT JOIN pg_attribute a ON (a.attrelid, a.attnum) = (i.indrelid, key.attnum)
                    WHERE key.ordinal <= i.indnkeyatts ORDER BY key.ordinal
                )
            )) ORDER BY idx.relname)
            FROM pg_index i
            JOIN pg_class idx ON idx.oid = i.indexrelid
            JOIN pg_am access_method ON access_method.oid = idx.relam
            WHERE i.indrelid = r.oid
        ), '[]'::jsonb),
        'triggers', COALESCE((
            SELECT jsonb_agg(jsonb_build_object('name', t.tgname, 'enabled', t.tgenabled,
                'definition', pg_get_triggerdef(t.oid)) ORDER BY t.tgname)
            FROM pg_trigger t
            WHERE t.tgrelid = r.oid AND NOT t.tgisinternal
        ), '[]'::jsonb)
    ) AS description
    FROM relations r WHERE r.relkind IN ('r', 'p', 'f')
)
SELECT jsonb_build_object(
    'schema', :'audit_schema',
    'schemaExists', EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = :'audit_schema'),
    'serverVersion', current_setting('server_version'),
    'migrations', :'audit_migrations'::jsonb,
    'migrationChecksums', :'audit_migration_checksums'::jsonb,
    'ledger', :'audit_ledger'::jsonb,
    'tables', COALESCE((SELECT jsonb_agg(description ORDER BY relname) FROM table_catalog), '[]'::jsonb),
    'views', COALESCE((
        SELECT jsonb_agg(jsonb_build_object('name', r.relname, 'materialized', r.relkind = 'm',
            'owner', pg_get_userbyid(r.relowner), 'acl', to_jsonb(r.relacl),
            'options', COALESCE(to_jsonb(r.reloptions), '[]'::jsonb),
            'definition', pg_get_viewdef(r.oid)) ORDER BY r.relname)
        FROM relations r WHERE r.relkind IN ('v', 'm')
    ), '[]'::jsonb),
    'routines', COALESCE((
        SELECT jsonb_agg(jsonb_build_object(
            'name', routine.proname, 'arguments', pg_get_function_identity_arguments(routine.oid),
            'kind', routine.prokind, 'owner', pg_get_userbyid(routine.proowner),
            'acl', to_jsonb(routine.proacl),
            'securityDefiner', routine.prosecdef, 'leakproof', routine.proleakproof,
            'definition', pg_get_functiondef(routine.oid)
        ) ORDER BY routine.proname, pg_get_function_identity_arguments(routine.oid))
        FROM pg_proc routine JOIN pg_namespace namespace ON namespace.oid = routine.pronamespace
        WHERE namespace.nspname = :'audit_schema' AND routine.prokind IN ('f', 'p', 'w')
    ), '[]'::jsonb),
    'sequences', COALESCE((
        SELECT jsonb_agg(jsonb_build_object(
            'name', relation.relname, 'type', format_type(sequence.seqtypid, NULL),
            'owner', pg_get_userbyid(relation.relowner), 'acl', to_jsonb(relation.relacl),
            'start', sequence.seqstart, 'increment', sequence.seqincrement,
            'min', sequence.seqmin, 'max', sequence.seqmax, 'cache', sequence.seqcache, 'cycle', sequence.seqcycle
        ) ORDER BY relation.relname)
        FROM pg_sequence sequence JOIN pg_class relation ON relation.oid = sequence.seqrelid
        JOIN pg_namespace namespace ON namespace.oid = relation.relnamespace
        WHERE namespace.nspname = :'audit_schema'
    ), '[]'::jsonb)
);

COMMIT;

-- Physical bytes belong to the whole relation, never to one tenant.
SELECT jsonb_build_object(
    'kind', 'relation', 'table', c.relname,
    'table_bytes', pg_table_size(c.oid), 'index_bytes', pg_indexes_size(c.oid),
    'total_bytes', pg_total_relation_size(c.oid)
)
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = :'inventory_schema' AND c.relkind = 'r' AND c.relname NOT IN ('schema_migrations', 'runtime_grant_checksums')
ORDER BY c.relname;

-- Build one SELECT per base table. No functions, temporary tables or files are
-- created. Only quoted identifiers, literals and the fixed expressions below
-- enter the commands. No user content or row values become SQL.
WITH relations AS (
    SELECT c.oid, c.relname, array_agg(a.attname::text) AS cols
    FROM pg_class c
    JOIN pg_namespace n ON n.oid = c.relnamespace
    JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
    WHERE n.nspname = :'inventory_schema' AND c.relkind = 'r' AND c.relname NOT IN ('schema_migrations', 'runtime_grant_checksums')
    GROUP BY c.oid, c.relname
), fk_edges AS (
    -- A separate semi-join per complete FK lets the planner batch each scan
    -- instead of evaluating a correlated OR for every parent. Include CASCADE
    -- and SET NULL as they also affect other rows.
    SELECT fk.confrelid AS parent, fk.oid,
        format('SELECT p.ctid AS row_tid FROM ONLY %I.%I p WHERE EXISTS
                (SELECT 1 FROM %I.%I child WHERE %s)',
            :'inventory_schema', r.relname, ns.nspname, c.relname,
            string_agg(format('child.%I = p.%I', ca.attname, pa.attname), ' AND ' ORDER BY k.i)) AS match_sql
    FROM pg_constraint fk
    JOIN relations r ON r.oid = fk.confrelid
    JOIN pg_class c ON c.oid = fk.conrelid
    JOIN pg_namespace ns ON ns.oid = c.relnamespace
    CROSS JOIN LATERAL generate_subscripts(fk.conkey, 1) k(i)
    JOIN pg_attribute ca ON ca.attrelid = fk.conrelid AND ca.attnum = fk.conkey[k.i]
    JOIN pg_attribute pa ON pa.attrelid = fk.confrelid AND pa.attnum = fk.confkey[k.i]
    WHERE fk.contype = 'f'
    GROUP BY fk.confrelid, fk.oid, r.relname, ns.nspname, c.relname
), fk_matches AS (
    -- De-duplicate within this one relation and statement. Tuple locations
    -- never leave the query and are not identities across snapshots.
    SELECT parent, format('LEFT JOIN (%s) refs ON refs.row_tid = b.ctid',
                           string_agg(match_sql, ' UNION ' ORDER BY oid)) AS fk_join
    FROM fk_edges GROUP BY parent
), sources AS (
    SELECT relname,
        CASE WHEN 'tenant_id' = ANY(cols) THEN 'b.tenant_id'
             WHEN relname = 'tenants' THEN 'b.id'
             WHEN relname IN ('cross_space_event_authorizations', 'sign_in_tickets') THEN 'owner_scope.tenant_id'
             ELSE 'NULL::text' END AS owner_expr,
        CASE relname
            WHEN 'cross_space_event_authorizations' THEN
                format('LEFT JOIN %I.event_outbox owner_scope ON owner_scope.event_id = b.event_id', :'inventory_schema')
            WHEN 'sign_in_tickets' THEN
                format('LEFT JOIN %I.sign_in_transactions owner_scope ON owner_scope.state_digest = b.state_digest', :'inventory_schema')
            ELSE '' END AS owner_join,
        CASE WHEN 'created_at' = ANY(cols) THEN 'created_at'
             WHEN 'occurred_at' = ANY(cols) THEN 'occurred_at'
             WHEN 'processed_at' = ANY(cols) THEN 'processed_at'
             WHEN relname = 'agent_attempts' THEN 'claimed_at'
             WHEN relname = 'automation_collection_batches' THEN 'started_at'
             WHEN relname = 'record_node_intents' THEN 'accepted_at'
             WHEN relname = 'record_review_issues' THEN 'raised_at'
             WHEN relname = 'record_comment_mentions' THEN 'first_mentioned_at'
             WHEN relname = 'metric_chart_snapshots' THEN 'captured_at'
             WHEN relname IN ('project_config_revisions', 'project_template_revisions',
                              'tenant_work_calendar_revisions') THEN 'published_at'
             WHEN 'issued_at' = ANY(cols) THEN 'issued_at'
             WHEN relname = 'message_quarantine' THEN 'failed_at' END AS birth,
        CASE WHEN 'updated_at' = ANY(cols) THEN 'updated_at'
             WHEN relname = 'record_field_clocks' THEN 'changed_at' END AS changed,
        CASE WHEN fk_join IS NULL THEN 'false' ELSE 'refs.row_tid IS NOT NULL' END AS referenced,
        fk_join
    FROM relations r LEFT JOIN fk_matches ON parent = r.oid
), expressions AS (
    SELECT *,
        -- Include zero counts for all tenants, and a separate NULL group for
        -- global tables and unscoped account setup records.
        CASE WHEN owner_expr = 'NULL::text' THEN 'SELECT NULL::text AS tenant_id'
             ELSE format('SELECT id AS tenant_id FROM %I.tenants', :'inventory_schema') ||
                  CASE WHEN relname = 'account_setups' THEN ' UNION ALL SELECT NULL::text' ELSE '' END
             END AS scope_sql,
        CASE WHEN birth IS NULL THEN 'NULL::boolean'
             ELSE format('b.%I > w.start_at AND b.%I <= w.end_at', birth, birth) END AS added_expr,
        CASE WHEN changed IS NULL THEN 'NULL::boolean'
             ELSE format('b.%I > w.start_at AND b.%I <= w.end_at', changed, changed) ||
                CASE WHEN birth = 'created_at' THEN ' AND b.updated_at > b.created_at' ELSE '' END
             END AS changed_expr
    FROM sources
)
SELECT format($query$
    WITH w AS (
        SELECT %1$L::timestamptz - interval '24 hours' AS start_at, %1$L::timestamptz AS end_at
    ), measured AS (
        SELECT %2$s AS tenant_id, pg_column_size(b) AS bytes,
               (%3$s) AS added, (%4$s) AS changed, (%5$s) AS referenced
        FROM ONLY %6$I.%7$I b %8$s %12$s CROSS JOIN w
    ), totals AS (
        SELECT tenant_id, count(*) AS rows, sum(bytes) AS row_bytes,
               count(*) FILTER (WHERE added) AS added_rows, sum(bytes) FILTER (WHERE added) AS added_bytes,
               count(*) FILTER (WHERE changed) AS changed_rows, sum(bytes) FILTER (WHERE changed) AS changed_bytes,
               count(*) FILTER (WHERE referenced) AS referenced_rows,
               sum(bytes) FILTER (WHERE referenced) AS referenced_bytes
        FROM measured GROUP BY tenant_id
    ), scopes AS (
        -- Historical rows may outlive the directory entry.
        %9$s UNION SELECT tenant_id FROM totals
    )
    SELECT jsonb_build_object(
        'kind', 'table', 'table', %7$L, 'tenant_id', s.tenant_id,
        'rows', coalesce(t.rows, 0), 'row_bytes', coalesce(t.row_bytes, 0),
        'added_clock', %10$L::text, 'changed_clock', %11$L::text,
        'added_rows', CASE WHEN %10$L IS NOT NULL THEN coalesce(t.added_rows, 0) END,
        'added_row_bytes', CASE WHEN %10$L IS NOT NULL THEN coalesce(t.added_bytes, 0) END,
        'changed_rows', CASE WHEN %11$L IS NOT NULL THEN coalesce(t.changed_rows, 0) END,
        'changed_row_bytes', CASE WHEN %11$L IS NOT NULL THEN coalesce(t.changed_bytes, 0) END,
        'fk_referenced_rows', coalesce(t.referenced_rows, 0),
        'fk_referenced_row_bytes', coalesce(t.referenced_bytes, 0),
        'deletable_rows', NULL, 'deletable_row_bytes', NULL
    )
    FROM scopes s LEFT JOIN totals t ON t.tenant_id IS NOT DISTINCT FROM s.tenant_id
    ORDER BY s.tenant_id
$query$, :'as_of', owner_expr, added_expr, changed_expr, referenced,
          :'inventory_schema', relname, owner_join, scope_sql, birth, changed, fk_join)
FROM expressions ORDER BY relname
\gexec

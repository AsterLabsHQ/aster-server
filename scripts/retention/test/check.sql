-- Assertions intentionally fail on absent JSON properties and duplicate groups.
DO $$
DECLARE
    expected jsonb;
    relations integer;
BEGIN
    IF (SELECT doc FROM result ORDER BY seq LIMIT 1) @>
        '{"kind":"snapshot","read_only":true,"isolation":"repeatable read","deletion_enabled":false,
          "as_of":"2026-12-12T00:00:00+00:00","window_start":"2026-12-11T00:00:00+00:00"}' IS NOT TRUE
       OR (SELECT doc FROM result ORDER BY seq DESC LIMIT 1) @>
        '{"kind":"complete","as_of":"2026-12-12T00:00:00+00:00"}' IS NOT TRUE THEN
        RAISE EXCEPTION 'Incomplete inventory or unsafe transaction';
    END IF;
    IF EXISTS (SELECT FROM result WHERE doc::text ~ 'private-fixture|fixture.invalid|schema_migrations|runtime_grant_checksums') THEN
        RAISE EXCEPTION 'Inventory exposed non-metric data';
    END IF;
    SELECT count(*) INTO relations FROM pg_class WHERE relnamespace = 'public'::regnamespace
        AND relkind = 'r' AND relname NOT IN ('schema_migrations', 'runtime_grant_checksums');
    IF (SELECT count(*) FROM result WHERE doc->>'kind' = 'relation') <> relations
       OR (SELECT count(DISTINCT doc->>'table') FROM result WHERE doc->>'kind' = 'table') <> relations
       OR EXISTS (SELECT FROM result GROUP BY doc->>'kind', doc->>'table', doc->>'tenant_id', doc->>'metric'
                  HAVING count(*) > 1) THEN
        RAISE EXCEPTION 'Missing coverage or duplicate grouping';
    END IF;
    IF EXISTS (SELECT FROM result WHERE doc->>'kind' = 'table' AND
          (doc @> '{"deletable_rows":null,"deletable_row_bytes":null}') IS NOT TRUE)
       OR EXISTS (SELECT FROM result WHERE doc->>'kind' IN ('table','detail')
                  AND (doc->>'rows')::int > 0 AND coalesce((doc->>'row_bytes')::bigint,0) <= 0)
       OR EXISTS (SELECT FROM result WHERE doc->>'kind' = 'relation'
                  AND ((doc->>'total_bytes')::bigint =
                       (doc->>'table_bytes')::bigint + (doc->>'index_bytes')::bigint) IS NOT TRUE) THEN
        RAISE EXCEPTION 'Invalid measurements or unfounded disposal decision';
    END IF;
    FOR expected IN SELECT value FROM jsonb_array_elements('[
        {"kind":"table","table":"audit_events","tenant_id":"alpha","rows":4,"added_rows":1,"fk_referenced_rows":3},
        {"kind":"table","table":"audit_events","tenant_id":"beta","rows":1,"added_rows":0,"fk_referenced_rows":0},
        {"kind":"table","table":"projects","tenant_id":"beta","changed_rows":1},
        {"kind":"table","table":"member_notifications","tenant_id":"alpha","rows":4,"fk_referenced_rows":4},
        {"kind":"table","table":"member_notifications","tenant_id":"beta","rows":1,"fk_referenced_rows":1},
        {"kind":"table","table":"message_quarantine","tenant_id":null,"rows":1,"added_rows":1},
        {"kind":"table","table":"message_inbox_streams","tenant_id":"historical","rows":1},
        {"kind":"table","table":"search_documents","tenant_id":"beta","rows":0,"added_rows":null,"changed_rows":null},
        {"kind":"table","table":"idempotency_keys","tenant_id":"beta","rows":0},
        {"table":"audit_events","tenant_id":"alpha","metric":"archive_unverified_90d","rows":3},
        {"table":"audit_events","tenant_id":"beta","metric":"past_365d","rows":1},
        {"table":"member_notifications","tenant_id":"alpha","metric":"unread_held","rows":1},
        {"table":"member_notifications","tenant_id":"alpha","metric":"read_within_90d","rows":1},
        {"table":"member_notifications","tenant_id":"alpha","metric":"read_past_90d_action_hold","rows":1},
        {"table":"member_notifications","tenant_id":"alpha","metric":"read_past_90d_review","rows":1},
        {"table":"member_notifications","tenant_id":"beta","metric":"unread_held","rows":1},
        {"table":"event_outbox","tenant_id":"alpha","metric":"past_30d_held","rows":3},
        {"table":"event_log_positions","tenant_id":"alpha","metric":"past_30d_held","rows":3},
        {"table":"message_outbox","tenant_id":"alpha","metric":"past_30d_held","rows":3},
        {"table":"message_relay_queue","tenant_id":"alpha","metric":"past_30d_held","rows":2},
        {"table":"message_relay_queue","tenant_id":"alpha","metric":"terminal","rows":2},
        {"table":"message_relay_queue","tenant_id":"alpha","metric":"pending","rows":1,"oldest_pending_seconds":11318400},
        {"table":"event_webhook_deliveries","tenant_id":"alpha","metric":"terminal","rows":2},
        {"table":"event_webhook_deliveries","tenant_id":"alpha","metric":"failed_replay_candidate","rows":1},
        {"table":"event_webhook_deliveries","tenant_id":"alpha","metric":"pending","rows":1,"oldest_pending_seconds":3600,"oldest_due_seconds":1800},
        {"table":"background_job_leases","tenant_id":"beta","metric":"dead_letter","rows":1},
        {"table":"idempotency_keys","tenant_id":"alpha","metric":"active_idempotency","rows":1},
        {"table":"space_access_requests","tenant_id":"beta","metric":"embedded_idempotency","rows":1},
        {"table":"project_cross_space_field_bindings","tenant_id":"alpha","metric":"peer_config_reference","rows":2},
        {"table":"project_config_revisions","tenant_id":"alpha","metric":"peer_config_pinned","rows":1}
    ]'::jsonb) LOOP
        IF (SELECT count(*) FROM result WHERE doc @> expected) <> 1 THEN
            RAISE EXCEPTION 'Expected exactly one match for %', expected;
        END IF;
    END LOOP;
    IF EXISTS (SELECT FROM result WHERE doc->>'tenant_id' = 'beta'
               AND doc->>'metric' IN ('active_idempotency','failed_replay_candidate','peer_config_pinned'))
       OR EXISTS (SELECT FROM result WHERE doc->>'table' = 'message_quarantine'
                  AND doc->>'tenant_id' IS NOT NULL) THEN
        RAISE EXCEPTION 'Unexpected tenant attribution';
    END IF;
END $$;

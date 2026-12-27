-- Test database only. The inventory reference time is 2026-12-12 00:00:00 UTC.
BEGIN;
SET LOCAL TIME ZONE 'UTC';
SET LOCAL search_path = public;

DO $$
BEGIN
    IF EXISTS (SELECT FROM tenants) THEN
        RAISE EXCEPTION 'retention tests require an empty, disposable database';
    END IF;
END $$;

-- Both tenants deliberately reuse local identifiers.
INSERT INTO tenants (id, name, slug, created_at, updated_at)
VALUES ('alpha', 'Alpha', 'alpha', '2025-01-01', '2025-01-01'),
       ('beta', 'Beta', 'beta', '2025-01-01', '2025-01-01');
INSERT INTO tenant_members (tenant_id, id, kind, name, created_at)
SELECT t.id, m.id, 'agent', m.id, '2025-01-01'
FROM tenants t CROSS JOIN (VALUES ('m'), ('reviewer')) AS m(id);
INSERT INTO spaces (tenant_id, id, name, created_at, updated_at)
SELECT id, 's', 'Space', '2025-01-01', '2025-01-01' FROM tenants;
INSERT INTO projects (tenant_id, id, name, space_id, created_at, updated_at)
SELECT id, 'p', 'Project', 's', '2025-01-01', '2025-01-01' FROM tenants;

-- Old read result, exact boundary, unread result, still actionable read review.
INSERT INTO space_access_requests (tenant_id, space_id, id, applicant_member_id, reason,
    status, idempotency_key, decided_by_member_id, created_at, decided_at)
SELECT t.id, 's', '00000000-0000-7000-8000-00000000000' || n, 'm', 'fixture',
       CASE WHEN n = 4 THEN 'pending' ELSE 'rejected' END, 'key-' || n,
       CASE WHEN n <> 4 THEN 'reviewer' END, '2026-08-01',
       CASE WHEN n <> 4 THEN timestamptz '2026-08-02' END
FROM tenants t CROSS JOIN generate_series(1, 4) AS g(n)
WHERE t.id = 'alpha' OR n = 3;
INSERT INTO space_access_request_recipients (tenant_id, space_id, request_id, member_id)
SELECT tenant_id, space_id, id, 'reviewer' FROM space_access_requests;
INSERT INTO member_notifications (tenant_id, id, recipient_member_id, kind, created_at, latest_at, read_at)
SELECT tenant_id, id, CASE WHEN status = 'pending' THEN 'reviewer' ELSE 'm' END,
       CASE WHEN status = 'pending' THEN 'space_access_review' ELSE 'space_access_result' END,
       coalesce(decided_at, created_at), coalesce(decided_at, created_at),
       CASE right(id, 1)
         WHEN '1' THEN timestamptz '2026-12-12' - interval '90 days 1 second'
         WHEN '2' THEN timestamptz '2026-12-12' - interval '90 days'
         WHEN '4' THEN timestamptz '2026-12-12' - interval '91 days'
       END
FROM space_access_requests;
INSERT INTO member_space_access_notifications
    (tenant_id, notification_id, space_id, request_id, recipient_member_id, kind)
SELECT tenant_id, id, 's', id, recipient_member_id, kind FROM member_notifications;

-- Three old source events are pinned by the outbox. Two audits are unreferenced.
INSERT INTO audit_events (tenant_id, id, project_id, actor_member_id, request_id,
    event_type, resource_type, resource_id, resource_revision, details, occurred_at)
SELECT tenant_id, id, 'p', 'm', id, 'project.config_published', 'project_config', 'p',
       revision, jsonb_build_object('revision', revision, 'marker', 'private-fixture-value'), happened
FROM (VALUES ('alpha', 'e1', 1, timestamptz '2026-08-01'),
             ('alpha', 'e2', 2, timestamptz '2026-08-02'),
             ('alpha', 'e3', 3, timestamptz '2026-08-03'),
             ('alpha', 'e4', 4, timestamptz '2026-12-11 23:00'),
             ('beta',  'e5', 1, timestamptz '2025-01-01')) AS e(tenant_id, id, revision, happened);
INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition, published_at)
SELECT tenant_id, project_id, resource_revision, jsonb_build_object('revision', resource_revision),
       '{}', occurred_at
FROM audit_events WHERE event_type = 'project.config_published';
INSERT INTO event_outbox (tenant_id, event_id, project_id, event_type, schema_version,
    payload, customer_visible, customer_payload, occurred_at)
SELECT tenant_id, id, project_id, event_type, 1,
       envelope || jsonb_build_object('actor', jsonb_build_object('kind', 'member', 'memberId', actor_member_id),
                                      'data', details),
       true, envelope || jsonb_build_object('actor', jsonb_build_object('kind', 'member'),
                                            'data', jsonb_build_object('revision', resource_revision)), occurred_at
FROM audit_events
CROSS JOIN LATERAL (SELECT jsonb_build_object(
    'event_id', id, 'type', event_type, 'schema_version', 1, 'occurred_at', occurred_at,
    'tenant_id', tenant_id, 'project_id', project_id,
    'resource', jsonb_build_object('type', resource_type, 'id', resource_id, 'revision', resource_revision)
) AS envelope) public_event
WHERE id IN ('e1', 'e2', 'e3') ORDER BY id;
INSERT INTO event_log_streams (tenant_id, scope_kind, scope_id, last_sequence)
VALUES ('alpha', 'project', 'p', 3);
INSERT INTO event_log_positions (tenant_id, scope_kind, scope_id, stream_sequence, event_id,
    event_type, occurred_at, outbox_position)
SELECT tenant_id, 'project', project_id, row_number() OVER (ORDER BY event_id), event_id,
       event_type, occurred_at, "position" FROM event_outbox;

INSERT INTO message_relay_streams (tenant_id, source, destination, partition_key, last_sequence)
VALUES ('alpha', 'urn:aster:project', 'aster.project.v1', 'alpha/project/p', 3);
INSERT INTO message_outbox (tenant_id, source, event_id, destination, partition_key, headers, payload, digest, created_at)
SELECT tenant_id, 'urn:aster:project', gen_random_uuid(), 'aster.project.v1', 'alpha/project/p',
       '{}', 'private-fixture-message', decode(repeat('00', 32), 'hex'), occurred_at FROM event_outbox;
INSERT INTO message_relay_queue (tenant_id, source, destination, partition_key, stream_sequence, event_id,
    created_at, available_at, published_at)
SELECT tenant_id, source, destination, partition_key, row_number() OVER (ORDER BY created_at), event_id,
       created_at, created_at, CASE WHEN created_at < '2026-08-03' THEN created_at END FROM message_outbox;
INSERT INTO message_offsets (consumer, cluster_id, topic_id, group_id, partition, next_offset)
VALUES ('test', 'cluster', gen_random_uuid(), 'group', 0, 9);
INSERT INTO message_quarantine (consumer, cluster_id, topic_id, group_id, partition, offset_id, topic,
    reason, failures, raw_headers, digest, failed_at, paused)
SELECT consumer, cluster_id, topic_id, group_id, partition, next_offset, 'aster.project.v1',
       'invalid_key', 5, 'private-fixture-headers', decode(repeat('00', 32), 'hex'), '2026-12-11 23:00', true
FROM message_offsets;
INSERT INTO message_inbox_streams (consumer, tenant_id, stream_kind, stream_key, last_sequence)
VALUES ('test', 'historical', 'project', 'p', 1);
INSERT INTO idempotency_keys (tenant_id, project_id, member_id, operation, key, request_hash, response, created_at)
VALUES ('alpha', 'p', 'm', 'create_record', 'private-fixture-key', decode(repeat('00', 32), 'hex'),
        '{}', '2025-01-01');

-- The replay clock starts at the latest failure, not the original event time.
INSERT INTO applications (id, tenant_id, name, visibility, scopes, created_at)
VALUES ('app', 'alpha', 'Fixture', 'private', ARRAY['events:read'], '2025-01-01');
INSERT INTO application_installations (tenant_id, id, application_id, authorized_scopes, secret_digest, created_at)
VALUES ('alpha', 'install', 'app', ARRAY['events:read'], decode(repeat('00', 32), 'hex'), '2025-01-01');
INSERT INTO application_project_grants (tenant_id, installation_id, project_id, role)
VALUES ('alpha', 'install', 'p', 'viewer');
INSERT INTO event_subscriptions (tenant_id, id, project_id, installation_id, authorization_id,
    event_types, endpoint_url, signing_seed, cursor_key, start_sequence, state, created_at, activated_at)
SELECT tenant_id, 'sub', project_id, installation_id, authorization_id,
       ARRAY['project.config_published'], 'https://fixture.invalid/callback',
       decode(repeat('01', 32), 'hex'), decode(repeat('02', 32), 'hex'), 0, 'active',
       '2025-01-01', '2025-01-01' FROM application_project_grants;
INSERT INTO event_webhook_deliveries (tenant_id, subscription_id, id, event_id, event_type,
    outbox_position, payload, occurred_at, created_at, status, attempt_count, cycle_attempts,
    deadline_at, last_attempt_at, finished_at, failure_reason, next_attempt_at)
SELECT o.tenant_id, 'sub', 'd-' || o.event_id, o.event_id, o.event_type, o."position", o.customer_payload,
       o.occurred_at, coalesce(f.finished - interval '1 hour', timestamptz '2026-12-11 23:00'),
       CASE WHEN f.finished IS NULL THEN 'pending' ELSE 'failed' END,
       (f.finished IS NOT NULL)::int, (f.finished IS NOT NULL)::int,
       f.finished + interval '24 hours', f.finished, f.finished,
       CASE WHEN f.finished IS NULL THEN '' ELSE 'http_status' END,
       CASE WHEN f.finished IS NULL THEN timestamptz '2026-12-11 23:30' END
FROM event_outbox o JOIN (VALUES ('e1', timestamptz '2026-12-05'),
                                 ('e2', timestamptz '2026-12-04 23:59:59'),
                                 ('e3', NULL)) AS f(event_id, finished) USING (event_id);
INSERT INTO background_job_leases (queue_kind, tenant_id, scope_id, job_key, attempts, blocked_at)
VALUES ('test', 'beta', 'p', 'blocked', 3, '2026-12-11');

-- Two fields reference the same historical peer version. The other tenant
-- has its own version with identical local identifiers and no such binding.
INSERT INTO spaces (tenant_id, id, name, created_at, updated_at)
SELECT id, 'peer-space', 'Peer', '2025-01-01', '2025-01-01' FROM tenants;
INSERT INTO projects (tenant_id, id, name, space_id, created_at, updated_at)
SELECT id, 'peer', 'Peer', 'peer-space', '2025-01-01', '2025-01-01' FROM tenants;
UPDATE projects SET updated_at = '2026-12-11 22:00' WHERE tenant_id = 'beta' AND id = 'p';
INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition)
SELECT id, 'peer', 1, '{}', '{}' FROM tenants;
INSERT INTO cross_space_relations (tenant_id, id, name, reverse_name, source_space_id, source_project_id,
    source_type_id, target_space_id, target_project_id, target_type_id, state, revision)
VALUES ('alpha', 'rel', 'src', 'dst', 's', 'p', 'type', 'peer-space', 'peer', 'type', 'revoked', 1),
       ('alpha', 'rel2', 'other', 'reverse', 's', 'p', 'type', 'peer-space', 'peer', 'type', 'active', 1);
INSERT INTO project_cross_space_field_binding_revisions (tenant_id, project_id, revision)
VALUES ('alpha', 'p', 1);
INSERT INTO project_cross_space_field_bindings (tenant_id, project_id, type_id, field_id, relation_id, candidate_scope, peer_config_revision)
VALUES ('alpha', 'p', 'type', 'a', 'rel', '{}', 1), ('alpha', 'p', 'type', 'b', 'rel2', '{}', 1);
COMMIT;

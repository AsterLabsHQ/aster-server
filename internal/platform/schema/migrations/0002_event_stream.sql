-- Stop previous-version writers and consumers before applying this migration.
-- The relay queue holds the durable order independently of outbox payloads.
ALTER TABLE event_relay_streams DROP CONSTRAINT event_relay_streams_last_sequence_check,
    ADD CONSTRAINT event_relay_streams_last_sequence_check CHECK (last_sequence >= 0);

ALTER TABLE event_relay_queue ADD COLUMN outbox_position bigint CHECK (outbox_position > 0),
    ADD COLUMN trace_parent text,
    ADD COLUMN trace_state text;

UPDATE event_relay_queue q SET outbox_position = o.position
FROM event_outbox o WHERE (q.tenant_id, q.scope_kind, q.scope_id, q.event_id) =
    (o.tenant_id, 'project', o.project_id, o.event_id);

UPDATE event_relay_queue q SET outbox_position = o.position
FROM space_event_outbox o WHERE (q.tenant_id, q.scope_kind, q.scope_id, q.event_id) =
    (o.tenant_id, 'space', o.space_id, o.event_id);

CREATE UNIQUE INDEX event_relay_queue_outbox_position ON event_relay_queue (scope_kind, outbox_position)
    WHERE outbox_position IS NOT NULL;
CREATE INDEX event_relay_queue_project_type_sequence ON event_relay_queue (tenant_id, scope_id, event_type, stream_sequence)
    WHERE scope_kind = 'project';

ALTER TABLE event_subscriptions ADD COLUMN start_sequence bigint NOT NULL DEFAULT 0 CHECK (start_sequence >= 0),
    ADD CONSTRAINT event_subscriptions_pending_sequence_check CHECK (state <> 'pending_verification' OR start_sequence = 0);

-- Pre-upgrade project commands serialized outbox publication under the project
-- lock. A pruned anchor is translated to the boundary before the next raw row.
-- The project predicate is mandatory since these old positions were global.
UPDATE event_subscriptions s SET start_sequence = COALESCE((
    SELECT min(q.stream_sequence) - 1 FROM event_relay_queue q
    WHERE (q.tenant_id, q.scope_kind, q.scope_id) = (s.tenant_id, 'project', s.project_id)
      AND q.outbox_position > s.start_position
), (
    SELECT stream.last_sequence FROM event_relay_streams stream
    WHERE (stream.tenant_id, stream.scope_kind, stream.scope_id) = (s.tenant_id, 'project', s.project_id)
), 0)
WHERE s.start_position > 0;

UPDATE event_webhook_dispatch_progress p SET position = COALESCE((
    SELECT min(q.stream_sequence) - 1 FROM event_relay_queue q
    WHERE (q.tenant_id, q.scope_kind, q.scope_id) = (s.tenant_id, 'project', s.project_id)
      AND q.outbox_position > p.position
), (
    SELECT stream.last_sequence FROM event_relay_streams stream
    WHERE (stream.tenant_id, stream.scope_kind, stream.scope_id) = (s.tenant_id, 'project', s.project_id)
), 0)
FROM event_subscriptions s
WHERE (s.tenant_id, s.id) = (p.tenant_id, p.subscription_id) AND p.position > 0;

UPDATE automation_rule_revisions r SET start_position = COALESCE((
    SELECT min(q.stream_sequence) - 1 FROM event_relay_queue q
    WHERE (q.tenant_id, q.scope_kind, q.scope_id) = (r.tenant_id, 'project', r.project_id)
      AND q.outbox_position > r.start_position
), (
    SELECT stream.last_sequence FROM event_relay_streams stream
    WHERE (stream.tenant_id, stream.scope_kind, stream.scope_id) = (r.tenant_id, 'project', r.project_id)
), 0)
WHERE r.start_position > 0;

UPDATE automation_rule_progress p SET last_position = COALESCE((
    SELECT min(q.stream_sequence) - 1 FROM event_relay_queue q
    WHERE (q.tenant_id, q.scope_kind, q.scope_id) = (p.tenant_id, 'project', p.project_id)
      AND q.outbox_position > p.last_position
), (
    SELECT stream.last_sequence FROM event_relay_streams stream
    WHERE (stream.tenant_id, stream.scope_kind, stream.scope_id) = (p.tenant_id, 'project', p.project_id)
), 0)
WHERE p.last_position > 0;

package queues

import "context"

// Keep each statement in its owning reader. Even a branch suppressed by a
// SQL predicate would still require access to a queue already handed off.
func Project(ctx context.Context, s *Snapshot) error {
	if names := s.Take("workflow_upgrade"); len(names) > 0 {
		if err := s.Collect(s.Tx.QueryContext(ctx, JobInputsSQL+`
			SELECT 'workflow_upgrade',tenant_id,project_id,definition_revision::text,available_at
			FROM project_workflow_upgrade_jobs WHERE state='pending'`+JobTotalsSQL, s.At, s.Tenants, names)); err != nil {
			return err
		}
	}
	if names := s.Take("work_item_type_reuse"); len(names) > 0 {
		if err := s.Collect(s.Tx.QueryContext(ctx, JobInputsSQL+`
			SELECT 'work_item_type_reuse',tenant_id,target_project_id,
				CASE WHEN isfinite(next_attempt_at) THEN id||':'||((extract(epoch FROM next_attempt_at)*1000000)::bigint)::text END,
				CASE WHEN state IN ('active','blocked') THEN next_attempt_at END
			FROM work_item_type_reuses WHERE next_attempt_at IS NOT NULL`+JobTotalsSQL, s.At, s.Tenants, names)); err != nil {
			return err
		}
	}
	if names := s.Take("invitation_roles"); len(names) > 0 {
		if err := s.Collect(s.Tx.QueryContext(ctx, JobInputsSQL+`
			SELECT 'invitation_roles',i.tenant_id,'',i.id::text,i.accepted_at
			FROM tenant_invitations i
			WHERE i.accepted_at IS NOT NULL AND i.role_grants<>'[]'::jsonb
			AND NOT EXISTS (SELECT 1 FROM invitation_role_receipts r
				WHERE (r.tenant_id,r.invitation_id)=(i.tenant_id,i.id))`+JobTotalsSQL, s.At, s.Tenants, names)); err != nil {
			return err
		}
	}
	return nil
}

func WorkItem(ctx context.Context, s *Snapshot) error {
	if names := s.Take("record_node_intent"); len(names) > 0 {
		if err := s.Collect(s.Tx.QueryContext(ctx, JobInputsSQL+`
			SELECT 'record_node_intent',tenant_id,project_id,id::text,next_attempt_at
			FROM record_node_intents WHERE state='pending' AND next_attempt_at IS NOT NULL`+JobTotalsSQL, s.At, s.Tenants, names)); err != nil {
			return err
		}
	}
	if names := s.Take("cross_space_sync"); len(names) > 0 {
		if err := s.Collect(s.Tx.QueryContext(ctx, JobInputsSQL+`
			SELECT 'cross_space_sync',tenant_id,target_project_id,id,next_attempt_at
			FROM cross_space_sync_jobs WHERE status='pending'`+JobTotalsSQL, s.At, s.Tenants, names)); err != nil {
			return err
		}
	}
	if names := s.Take("record_import"); len(names) > 0 {
		if err := s.Collect(s.Tx.QueryContext(ctx, JobInputsSQL+`
			SELECT 'record_import',tenant_id,project_id,id::text,
				CASE WHEN expires_at>$1::timestamptz THEN greatest(queued_at,available_at) END
			FROM record_import_sessions WHERE queued_at IS NOT NULL AND status IN ('pending','running')`+JobTotalsSQL, s.At, s.Tenants, names)); err != nil {
			return err
		}
	}
	if names := s.Take("record_export"); len(names) > 0 {
		if err := s.Collect(s.Tx.QueryContext(ctx, JobInputsSQL+`
			SELECT 'record_export',tenant_id,project_id,id::text,created_at
			FROM record_exports WHERE status IN ('queued','running') AND expires_at>$1::timestamptz`+JobTotalsSQL, s.At, s.Tenants, names)); err != nil {
			return err
		}
	}
	if names := s.Take("record_batch"); len(names) > 0 {
		if err := s.Collect(s.Tx.QueryContext(ctx, JobInputsSQL+`
			SELECT 'record_batch',tenant_id,project_id,id::text,queued_at
			FROM record_batches WHERE status IN ('queued','running') AND expires_at>$1::timestamptz`+JobTotalsSQL, s.At, s.Tenants, names)); err != nil {
			return err
		}
	}
	return nil
}

func Planning(ctx context.Context, s *Snapshot) error {
	if names := s.Take("cross_project_node_start"); len(names) > 0 {
		if err := s.Collect(s.Tx.QueryContext(ctx, JobInputsSQL+`
			SELECT 'cross_project_node_start',tenant_id,project_id,id::text,ready_at
			FROM cross_project_node_start_jobs`+JobTotalsSQL, s.At, s.Tenants, names)); err != nil {
			return err
		}
	}
	return nil
}

// Insights reports the oldest event that the status spans of a project miss.
func Insights(ctx context.Context, s *Snapshot) error {
	if names := s.Take("work_item_status_spans"); len(names) > 0 {
		if err := s.Collect(s.Tx.QueryContext(ctx, JobInputsSQL+`
			SELECT 'work_item_status_spans',p.tenant_id,p.id,
				CASE WHEN progress.backfilled_at IS NULL THEN 'records:'||coalesce(progress.backfill_after_record_id::text,'')
					ELSE 'events:'||progress.last_sequence END,
				CASE WHEN progress.backfilled_at IS NULL THEN coalesce(progress.updated_at,p.created_at) ELSE pending.occurred_at END
			FROM projects p
			LEFT JOIN metric_status_span_progress progress ON (progress.tenant_id,progress.project_id)=(p.tenant_id,p.id)
			LEFT JOIN LATERAL (SELECT min(next.occurred_at) AS occurred_at
				FROM unnest(ARRAY['work_item.created','work_item.status_changed','work_item.workflow_migrated','work_item.type_changed']) AS kind(name)
				CROSS JOIN LATERAL (SELECT relay.occurred_at FROM event_relay_queue relay
					WHERE (relay.tenant_id,relay.scope_kind,relay.scope_id,relay.event_type)=(p.tenant_id,'project',p.id,kind.name)
						AND relay.stream_sequence>progress.last_sequence
					ORDER BY relay.stream_sequence LIMIT 1) next) pending ON true
			WHERE p.deleted_at IS NULL AND (progress.backfilled_at IS NULL OR pending.occurred_at IS NOT NULL)`+JobTotalsSQL, s.At, s.Tenants, names)); err != nil {
			return err
		}
	}
	return nil
}

func Asset(ctx context.Context, s *Snapshot) error {
	if names := s.Take("file_reconcile"); len(names) > 0 {
		if err := s.Collect(s.Tx.QueryContext(ctx, LeasesSQL, s.At, s.Tenants, names)); err != nil {
			return err
		}
	}
	// Stage and expiry are mutually exclusive. Classify each upload once.
	if names := s.Take("file_open", "file_seal", "file_verify", "file_expire", "file_gc"); len(names) > 0 {
		if err := s.Collect(s.Tx.QueryContext(ctx, JobInputsSQL+uploadSQL+JobTotalsSQL, s.At, s.Tenants, names)); err != nil {
			return err
		}
	}
	return nil
}

func Notification(ctx context.Context, s *Snapshot) error {
	if names := s.Take("notification_channel_delivery"); len(names) > 0 {
		if err := s.Collect(s.Tx.QueryContext(ctx, inputsSQL+deliveriesSQL+`
			SELECT 'notification_channel_delivery',tenant_id,status,coalesce(next_attempt_at,last_due_at),lease_expires_at
			FROM notification_channel_deliveries WHERE status IN ('pending','retrying','leased')`+deliveryTotalsSQL, s.At, s.Tenants, names)); err != nil {
			return err
		}
	}
	return nil
}

func OpenPlatform(ctx context.Context, s *Snapshot) error {
	if names := s.Take("webhook_delivery"); len(names) > 0 {
		if err := s.Collect(s.Tx.QueryContext(ctx, inputsSQL+deliveriesSQL+`
			SELECT 'webhook_delivery',tenant_id,status,coalesce(next_attempt_at,last_due_at),lease_expires_at
			FROM event_webhook_deliveries WHERE status IN ('pending','retrying','leased')`+deliveryTotalsSQL, s.At, s.Tenants, names)); err != nil {
			return err
		}
	}
	return nil
}

const (
	JobInputsSQL  = inputsSQL + JobsSQL
	LeasesSQL     = inputsSQL + entriesSQL + leaseSQL + totalsSQL
	inputsSQL     = `WITH inputs AS (SELECT $2::text[] AS tenant_ids, $3::text[] AS names), `
	JobsSQL       = `scheduled(queue,tenant_id,scope_id,job_key,due_at) AS (`
	entriesSQL    = `entries(queue,tenant_id,outcome,due_at) AS (`
	deliveriesSQL = `deliveries(queue,tenant_id,status,due_at,lease_expires_at) AS (`
)

// Claims and renewals move the polling hint job_ready_at to the lease end.
// Keep the original stage time and let the lease postpone failed attempts.
const uploadSQL = `SELECT q.queue,u.tenant_id,u.project_id,u.id::text,
		CASE q.queue WHEN 'file_expire' THEN u.expires_at
			WHEN 'file_gc' THEN u.delete_after
			ELSE u.stage_due_at END
	FROM file_uploads u CROSS JOIN LATERAL (SELECT CASE
		WHEN u.state='discarding' THEN 'file_gc'
		WHEN u.expires_at<=$1::timestamptz THEN 'file_expire'
		WHEN u.state='opening' THEN 'file_open'
		WHEN u.state='sealing' THEN 'file_seal'
		WHEN u.state='verifying' THEN 'file_verify' END AS queue) q
	WHERE u.state NOT IN ('committed','discarded') AND q.queue=ANY($3::text[])
		AND (q.queue<>'file_gc' OR (u.delete_after<=$1::timestamptz AND u.job_ready_at IS NOT NULL))`

// Lease retries can postpone a job's due time. An event rule's head keeps
// aging from its occurrence until the cursor moves, even during backoff.
const JobTotalsSQL = `), ` + entriesSQL + `
		SELECT s.queue,s.tenant_id,'queued',CASE WHEN s.queue='automation_event' THEN s.due_at
			WHEN s.due_at IS NOT NULL AND l.blocked_at IS NULL
			THEN greatest(s.due_at,CASE WHEN l.attempts>0 THEN l.available_at END) END
		FROM scheduled s LEFT JOIN background_job_leases l
			ON (l.queue_kind,l.tenant_id,l.scope_id,l.job_key)=(s.queue,s.tenant_id,s.scope_id,s.job_key)
		UNION ALL ` + leaseSQL + totalsSQL

const leaseSQL = `SELECT l.queue_kind,l.tenant_id,states.outcome,l.available_at
		FROM background_job_leases l CROSS JOIN LATERAL (VALUES
			('queued',l.queue_kind='file_reconcile' AND l.blocked_at IS NULL),
			('running',l.leased_until>$1::timestamptz),
			('retry_pending',l.attempts>0 AND l.blocked_at IS NULL AND coalesce(l.leased_until<=$1::timestamptz,true)),
			('dead_letter',l.blocked_at IS NOT NULL)
		) states(outcome,include) WHERE states.include AND l.queue_kind IN (SELECT unnest(names) FROM inputs)`

const deliveryTotalsSQL = `), ` + entriesSQL + `
		SELECT d.queue,d.tenant_id,states.outcome,d.due_at
		FROM deliveries d CROSS JOIN LATERAL (VALUES
			('queued',true),('running',d.lease_expires_at>$1::timestamptz),('retry_pending',d.status='retrying')
		) states(outcome,include) WHERE states.include
		UNION ALL SELECT queue_kind,tenant_id,'circuit_open',NULL FROM job_delivery_scopes
			WHERE blocked_until>$1::timestamptz AND queue_kind=ANY($3::text[])` + totalsSQL

const totalsSQL = `), buckets AS (
		SELECT queue,coalesce(array_position((SELECT tenant_ids FROM inputs),tenant_id),-1) AS slot,outcome,due_at FROM entries
	), totals AS (
		SELECT queue,coalesce(slot,0) AS slot,outcome,count(*) AS jobs,
			min(due_at) FILTER (WHERE outcome='queued' AND isfinite(due_at) AND due_at<=$1::timestamptz) AS oldest
		FROM buckets GROUP BY GROUPING SETS ((queue,slot,outcome),(queue,outcome))
	), dimensions AS (
		SELECT queue,slot,outcome FROM unnest((SELECT names FROM inputs)) AS queues(queue)
		CROSS JOIN generate_series(CASE WHEN cardinality((SELECT tenant_ids FROM inputs))>0 THEN -1 ELSE 0 END,
			coalesce(cardinality((SELECT tenant_ids FROM inputs)),0)) AS slots(slot)
		CROSS JOIN unnest(ARRAY['queued','running','retry_pending','dead_letter','circuit_open']) AS states(outcome)
		WHERE outcome<>'circuit_open' OR queue IN ('webhook_delivery','notification_channel_delivery')
	)
	SELECT queue,slot,outcome,coalesce(jobs,0),
		coalesce(extract(epoch FROM $1::timestamptz-oldest),0)::double precision
	FROM dimensions LEFT JOIN totals USING (queue,slot,outcome)`

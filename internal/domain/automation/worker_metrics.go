package automation

// EventBacklogSQL reads one outstanding stream head per active rule. Reuse the
// worker's cursor and occurrence key so claims and retries describe the same head.
const EventBacklogSQL = `SELECT job.queue_kind,rule.tenant_id,rule.project_id,job.id,next.occurred_at ` +
	automationQueue + `
	JOIN active_projects p ON (p.tenant_id,p.id) = (rule.tenant_id,rule.project_id)
	WHERE r.enabled`

// ScheduledBacklogTargetsSQL also covers unfinished collection batches when
// the rule is no longer active. Skip planning the source scans for idle queues.
const ScheduledBacklogTargetsSQL = `SELECT r.tenant_id,r.project_id,
	CASE WHEN r.trigger_event_type='work_item.date_reached' AND r.recurrence_generation IS NULL THEN 'automation_deadline'
		WHEN r.trigger_event_type='work_item.date_reached' THEN 'automation_recurring_deadline'
		WHEN r.trigger_event_type='work_item.dwell_elapsed' THEN 'automation_dwell'
		WHEN r.trigger_event_type='automation.collection_scheduled' THEN 'automation_collection'
		WHEN r.trigger_event_type='automation.recurring_scheduled' THEN 'automation_metric_digest' END AS queue
	FROM automation_rules h JOIN automation_rule_revisions r
		ON (r.tenant_id,r.project_id,r.rule_id,r.revision)=(h.tenant_id,h.project_id,h.id,h.current_revision)
	WHERE h.deleted_at IS NULL AND r.enabled AND r.trigger_event_type IN
		('work_item.date_reached','work_item.dwell_elapsed','automation.collection_scheduled','automation.recurring_scheduled')
	UNION SELECT tenant_id,project_id,'automation_collection' FROM automation_collection_batches WHERE status='running'`

// ScheduledBacklogSQL shares the worker's candidate and receipt checks before
// claim filtering. The observer joins each occurrence to its exact lease, so
// an in-flight occurrence retains its original schedule and is counted once.
const ScheduledBacklogSQL = `SELECT p.queue,p.tenant_id,p.id,candidate.job_id,candidate.scheduled_for
	FROM (SELECT t.queue,t.tenant_id,t.project_id AS id FROM (` + ScheduledBacklogTargetsSQL + `) t
		JOIN active_projects active ON (active.tenant_id,active.id)=(t.tenant_id,t.project_id)) p
	CROSS JOIN LATERAL (
		SELECT job_id,scheduled_for FROM (` + automationDeadlineCandidatesSQL + automationDeadlineUnconsumedSQL + `) q
			WHERE p.queue='automation_deadline'
		UNION ALL SELECT job_id,scheduled_for FROM (` + automationRecurringDeadlineCandidatesSQL + `) q
			WHERE p.queue='automation_recurring_deadline'
		UNION ALL SELECT job_id,scheduled_for FROM (` + automationDwellCandidatesSQL + automationDwellUnconsumedSQL + `) q
			WHERE p.queue='automation_dwell'
		UNION ALL SELECT job_id,scheduled_for FROM (` + automationCollectionCandidatesSQL + `) q
			WHERE p.queue='automation_collection'
		UNION ALL SELECT job_id,scheduled_for FROM (` + automationMetricDigestCandidatesSQL + `) q
			WHERE p.queue='automation_metric_digest'
	) candidate`

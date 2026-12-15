package automation

// EventBacklogSQL reads one outstanding stream head per active rule. Reuse the
// worker's cursor and occurrence key so claims and retries describe the same head.
const EventBacklogSQL = `SELECT job.queue_kind,rule.tenant_id,rule.project_id,job.id,next.occurred_at ` +
	automationQueue + `
	JOIN active_projects p ON (p.tenant_id,p.id) = (rule.tenant_id,rule.project_id)
	WHERE r.enabled`

// Probe for targets before planning the candidate scans for idle queues.
const ScheduledBacklogTargetsSQL = `SELECT r.tenant_id,r.project_id,
	CASE WHEN r.trigger_event_type='work_item.date_reached' AND r.recurrence_generation IS NULL THEN 'automation_deadline'
		WHEN r.trigger_event_type='work_item.date_reached' THEN 'automation_recurring_deadline'
		WHEN r.trigger_event_type='work_item.dwell_elapsed' THEN 'automation_dwell'
		WHEN r.trigger_event_type='automation.collection_scheduled' THEN 'automation_collection'
		WHEN r.trigger_event_type='automation.recurring_scheduled' THEN 'automation_metric_digest' END AS queue
	FROM automation_rules h JOIN automation_rule_revisions r
		ON (r.tenant_id,r.project_id,r.rule_id,r.revision)=(h.tenant_id,h.project_id,h.id,h.current_revision)
	WHERE h.deleted_at IS NULL AND r.enabled AND r.trigger_event_type IN
		('work_item.date_reached','work_item.dwell_elapsed','automation.collection_scheduled','automation.recurring_scheduled')`

// Only the collection worker needs to finish batches after a rule is disabled.
const CollectionBacklogTargetsSQL = ScheduledBacklogTargetsSQL + `
	UNION ALL SELECT tenant_id,project_id,'automation_collection' FROM automation_collection_batches WHERE status='running'`

// Each project contributes its candidates once, regardless of rule count.
// Keep the worker's receipt checks but leave lease state to the observer.
const (
	backlogProjectsSQL = `SELECT p.queue,p.tenant_id,p.id,candidate.job_id,candidate.scheduled_for
		FROM (SELECT DISTINCT t.queue,t.tenant_id,t.project_id AS id FROM (`
	backlogCandidatesSQL = `) t
			JOIN active_projects active ON (active.tenant_id,active.id)=(t.tenant_id,t.project_id)
			WHERE t.queue=$4::text) p CROSS JOIN LATERAL (`
	scheduledBacklogSQL = backlogProjectsSQL + ScheduledBacklogTargetsSQL + backlogCandidatesSQL

	DeadlineBacklogSQL          = scheduledBacklogSQL + automationDeadlineCandidatesSQL + automationDeadlineUnconsumedSQL + `) candidate`
	RecurringDeadlineBacklogSQL = scheduledBacklogSQL + automationRecurringDeadlineCandidatesSQL + `) candidate`
	DwellBacklogSQL             = scheduledBacklogSQL + automationDwellCandidatesSQL + automationDwellUnconsumedSQL + `) candidate`
	MetricDigestBacklogSQL      = scheduledBacklogSQL + automationMetricDigestCandidatesSQL + `) candidate`
	CollectionBacklogSQL        = backlogProjectsSQL + CollectionBacklogTargetsSQL + backlogCandidatesSQL + automationCollectionCandidatesSQL + `) candidate`
)

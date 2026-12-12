package planningcontract

const scheduleGraphKeysSQL = `WITH keys AS MATERIALIZED (
	SELECT DISTINCT hashtextextended(
		jsonb_build_array('planning_schedule_graph', $1::text, project.id)::text, 0) AS key
	FROM unnest($2::text[]) AS project(id)
)`

// ScheduleGraphReadLockSQL stabilizes the incident graph while applying or undoing a schedule.
// Bind the tenant and project IDs. Hold all project rows first, then take plan record locks.
const ScheduleGraphReadLockSQL = scheduleGraphKeysSQL + `
	SELECT pg_advisory_xact_lock_shared(key) FROM keys ORDER BY key`

// ScheduleGraphWriteLockSQL fences new incident edges on existing date-rule sources.
// Bind the tenant and the whole source-project set before processing any import rows.
const ScheduleGraphWriteLockSQL = scheduleGraphKeysSQL + `
	SELECT pg_advisory_xact_lock(key) FROM keys ORDER BY key`

// Package statussql shares projections of a work item row r across its readers.
package statussql

// Color prefers the published color for r so edits reach existing items.
// The pinned workflow covers statuses that are no longer published.
const Color = `COALESCE((
	SELECT published.status_colors->>r.status FROM project_record_flows published
	WHERE (published.tenant_id, published.project_id, published.type_id, published.flow_key) = (r.tenant_id, r.project_id, r.type_id, r.flow_key)
		AND published.config_revision = (SELECT definition.revision FROM project_config_revisions definition
			WHERE (definition.tenant_id, definition.project_id) = (r.tenant_id, r.project_id)
			AND (definition.revision = 1 OR definition.definition_draft_revision IS NOT NULL)
			ORDER BY definition.revision DESC LIMIT 1)
), (
	SELECT pinned.status_colors->>r.status FROM project_record_flows pinned
	WHERE (pinned.tenant_id, pinned.project_id, pinned.config_revision, pinned.type_id, pinned.flow_key)
		= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
), '')`

// SprintClocks and SprintClocksEnd enclose the condition that decides which
// sprint the caller may read. The result lists the clocks of the visible
// sprints that r has joined or left, so a move between hidden sprints changes
// nothing in it.
const (
	SprintClocks = `COALESCE((SELECT jsonb_agg(jsonb_build_array(clock.sprint_id,clock.generation) ORDER BY clock.sprint_id)
		FROM record_sprint_clocks clock
		JOIN records sprint ON (sprint.tenant_id,sprint.project_id,sprint.id)=(clock.tenant_id,clock.project_id,clock.sprint_id)
		WHERE (clock.tenant_id,clock.project_id,clock.record_id)=(r.tenant_id,r.project_id,r.id) AND `
	SprintClocksEnd = `), '[]'::jsonb)`
)

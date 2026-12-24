package db

// RecordStatusColorSQL is the color of the status of the work item r, or an
// empty text. The published workflow decides, so that a new color appears on
// all items at once. The version that the item uses fills in for a status or a
// workflow that is no longer published.
const RecordStatusColorSQL = `COALESCE((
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

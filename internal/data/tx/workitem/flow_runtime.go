package workitem

// RecordHasNewWorkflowVersionSQL checks whether record r has a newer published workflow snapshot.
const RecordHasNewWorkflowVersionSQL = `EXISTS (
	SELECT 1 FROM projects workflow_project
	JOIN project_record_flows workflow_pinned ON
		(workflow_pinned.tenant_id, workflow_pinned.project_id, workflow_pinned.config_revision, workflow_pinned.type_id, workflow_pinned.flow_key) =
		(r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
	LEFT JOIN project_record_flows workflow_available ON
		(workflow_available.tenant_id, workflow_available.project_id, workflow_available.config_revision, workflow_available.type_id, workflow_available.flow_key) =
		(r.tenant_id, r.project_id, COALESCE((SELECT revision FROM project_config_revisions
			WHERE (tenant_id, project_id) = (r.tenant_id, r.project_id)
			AND revision <= workflow_project.current_config_revision AND (revision = 1 OR definition_draft_revision IS NOT NULL)
			ORDER BY revision DESC LIMIT 1), 0), r.type_id, r.flow_key)
	WHERE (workflow_project.tenant_id, workflow_project.id) = (r.tenant_id, r.project_id)
		AND workflow_available.snapshot IS DISTINCT FROM workflow_pinned.snapshot
)`

// RecordHasNewWorkflowVersionAtSQL builds the SQL EXISTS predicate checking whether record r has a newer workflow snapshot.
func RecordHasNewWorkflowVersionAtSQL(projectSource, definitionRevision string) string {
	return `EXISTS (
	SELECT 1 FROM ` + projectSource + ` workflow_project
	JOIN project_record_flows workflow_pinned ON
		(workflow_pinned.tenant_id, workflow_pinned.project_id, workflow_pinned.config_revision, workflow_pinned.type_id, workflow_pinned.flow_key) =
		(r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
	LEFT JOIN project_record_flows workflow_available ON
		(workflow_available.tenant_id, workflow_available.project_id, workflow_available.config_revision, workflow_available.type_id, workflow_available.flow_key) =
		(r.tenant_id, r.project_id, ` + definitionRevision + `, r.type_id, r.flow_key)
	WHERE (workflow_project.tenant_id, workflow_project.id) = (r.tenant_id, r.project_id)
		AND workflow_available.snapshot IS DISTINCT FROM workflow_pinned.snapshot
)`
}

// RelatedViewSourceWorkflowSQL builds the SQL predicate matching workflow IDs for a related view source.
func RelatedViewSourceWorkflowSQL(alias, parameter string) string {
	return `(cardinality(` + parameter + `::text[]) = 0 OR ` + alias + `.flow_key = ANY(` + parameter + `::text[]))`
}

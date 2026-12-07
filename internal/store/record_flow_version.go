package store

// A retired workflow has no matching available snapshot, so it is also eligible to be upgraded.
// The caller's records alias r supplies the pin, including any override from a prior migration.
var recordHasNewWorkflowVersionSQL = recordHasNewWorkflowVersionAtSQL("projects",
	projectDefinitionRevisionSQL("r.tenant_id", "r.project_id", "workflow_project.current_config_revision"))

func recordHasNewWorkflowVersionAtSQL(projectSource, definitionRevision string) string {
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

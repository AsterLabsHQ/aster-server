package store

import (
	"context"
	"encoding/json"
)

// Materialize each available flow when the definition is published. Read paths can compare
// the exact pinned snapshots without parsing configuration or depending on revision numbers alone.
func (scope configScope) persistDefinitionRecordFlows(ctx context.Context, revision int64, definition ProjectDefinition) error {
	type definitionFlow struct {
		TypeID   string             `json:"type_id"`
		FlowKey  string             `json:"flow_key"`
		Snapshot recordFlowSnapshot `json:"snapshot"`
	}
	var flows []definitionFlow
	for _, kind := range definition.Types {
		workflowIDs := kind.WorkflowIDs
		if len(workflowIDs) == 0 {
			workflowIDs = []string{""}
		}
		for _, id := range workflowIDs {
			flow, err := buildRecordFlow(definition, kind, id, defaultWorkflow())
			if err != nil {
				return err
			}
			flows = append(flows, definitionFlow{kind.ID, id, flow})
		}
	}
	if len(flows) == 0 {
		return nil
	}
	encoded, err := json.Marshal(flows)
	if err != nil {
		return err
	}
	return scope.exec(ctx, `INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot)
		SELECT $1, $2, $3, type_id, flow_key, snapshot
		FROM jsonb_to_recordset($4::jsonb) AS available(type_id text, flow_key text, snapshot jsonb)`, revision, string(encoded))
}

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

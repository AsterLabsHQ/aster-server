package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

const maxProjectDefinitionBytes = 1 << 20

// loadProjectDefinition returns the definition a project configuration revision runs on. Every
// revision stores its own copy: the project owns its definition and nothing upstream changes it.
func loadProjectDefinition(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) (ProjectDefinition, error) {
	var definition ProjectDefinition
	var snapshot []byte
	err := tx.QueryRowContext(ctx, `SELECT definition FROM project_config_revisions
		WHERE (tenant_id, project_id, revision) = ($1, $2, $3)`, tenantID, projectID, revision).Scan(&snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return definition, missing("project_config_not_found", "项目配置版本不存在或无法访问")
	}
	if err != nil {
		return definition, err
	}
	if err := json.Unmarshal(snapshot, &definition); err != nil {
		return definition, err
	}
	definition.Revision = revision
	return definition, nil
}

// materializeProjectDefinition projects a definition onto the runtime read model of a project
// configuration: types with their bound fields and default workflow, and the relations.
func materializeProjectDefinition(definition ProjectDefinition) ProjectConfig {
	fields := indexBy(definition.Fields, func(field ProjectField) string { return field.ID })
	workflows := indexBy(definition.Workflows, func(workflow ProjectWorkflow) string { return workflow.ID })
	config := ProjectConfig{Modules: []Module{}, Types: make([]Type, 0, len(definition.Types)), Relations: slices.Clone(definition.Relations)}
	for _, kind := range definition.Types {
		materialized := Type{ID: kind.ID, Key: kind.Key, Name: kind.Name, IsTask: kind.IsTask, Disabled: kind.Disabled, Visibility: kind.Visibility,
			ReadGroupIDs: slices.Clone(kind.ReadGroupIDs), ActionPolicy: kind.ActionPolicy,
			WorkTimeTracking: kind.WorkTimeTracking,
			OverallSchedule:  cloneWorkItemOverallSchedule(kind.OverallSchedule),
			VisibilityRules:  cloneWorkItemVisibilityRules(kind.VisibilityRules),
			Fields:           make([]Field, 0, len(kind.FieldBindings)), Workflow: defaultWorkflow()}
		for _, binding := range kind.FieldBindings {
			materialized.Fields = append(materialized.Fields, binding.asProjectField(fields[binding.FieldID]))
		}
		if kind.DefaultWorkflowID != "" {
			workflow := workflows[kind.DefaultWorkflowID]
			materialized.Workflow = &Workflow{InitialStatusID: workflow.InitialStatusID, Statuses: slices.Clone(workflow.Statuses),
				Transitions: make([]WorkflowTransition, 0, len(workflow.Transitions))}
			for _, edge := range workflow.Transitions {
				materialized.Workflow.Transitions = append(materialized.Workflow.Transitions, WorkflowTransition{From: edge.From, To: edge.To})
			}
		}
		config.Types = append(config.Types, materialized)
	}
	return config
}

// validateProjectPublicationInScope validates a definition before it is published, including its
// references to the space's permission groups.
func validateProjectPublicationInScope(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, draft ProjectDefinition) error {
	if err := validateProjectPublication(draft); err != nil {
		return err
	}
	return validateSpacePermissionGroupReferences(ctx, tx, tenantID, spaceID, draft)
}

func validateSpacePermissionGroupReferences(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, draft ProjectDefinition) error {
	if err := validateSpaceActionPolicyGroups(ctx, tx, tenantID, spaceID, draft); err != nil {
		return err
	}
	return validateSpaceReadWriteGroupReferences(ctx, tx, tenantID, spaceID, draft)
}

func sameDefinition[T any](a, b T) bool {
	left, leftErr := json.Marshal(a)
	right, rightErr := json.Marshal(b)
	return leftErr == nil && rightErr == nil && bytes.Equal(left, right)
}

// ConfigurationIssue explains why a configuration change or creation cannot proceed as requested.
type ConfigurationIssue struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

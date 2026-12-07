package store

import (
	"context"
	"maps"
)

func (scope configScope) replayProjectDefinitionSimulation(ctx context.Context, draft ProjectDefinitionDraft,
	input ProjectDefinitionSimulationInput) (ProjectDefinitionSimulationResult, error) {
	var spaceID string
	if err := scope.tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`,
		scope.args()...).Scan(&spaceID); err != nil {
		return ProjectDefinitionSimulationResult{}, err
	}
	templates, err := loadTaskTemplates(ctx, scope.tx, scope.tenant, scope.project, draft.BaseProjectRevision)
	if err != nil {
		return ProjectDefinitionSimulationResult{}, err
	}
	config := materializeProjectDefinition(draft.Configuration)
	config.TaskTemplates, err = materializeTaskTemplateResources(templates, &draft.Configuration, true)
	if err != nil {
		return ProjectDefinitionSimulationResult{}, err
	}
	defaults, err := loadProjectRoleDefaultBindings(ctx, scope.tx, scope.tenant, scope.project)
	if err != nil {
		return ProjectDefinitionSimulationResult{}, err
	}
	liveBindings := make(map[string][]string, len(defaults.Bindings))
	for _, binding := range defaults.Bindings {
		liveBindings[binding.Key] = binding.MemberIDs
	}
	roleBindings := maps.Clone(liveBindings)
	maps.Copy(roleBindings, input.RoleDefaultBindings)
	nodeBindings := maps.Clone(liveBindings)
	maps.Copy(nodeBindings, input.NodeAssigneeBindings)
	sample := input.TemplateSimulationInput
	sample.NodeAssigneeBindings = nodeBindings
	result, err := replayDefinitionSimulation(ctx, scope.tx, scope.tenant, spaceID,
		projectTemplateContents{config: config, definition: draft.Configuration}, sample, definitionSimulationOptions{roleDefaultBindings: roleBindings})
	if err != nil {
		return ProjectDefinitionSimulationResult{}, err
	}
	if result.NodeFlow != nil {
		result.NodeFlow.RecordID = "project-definition-simulation"
	}
	return ProjectDefinitionSimulationResult{TemplateSimulationResult: result, ProjectID: scope.project,
		BaseProjectRevision: draft.BaseProjectRevision, RoleDefaultsRevision: defaults.Revision, RestoredFromRevision: draft.RestoredFromRevision}, nil
}

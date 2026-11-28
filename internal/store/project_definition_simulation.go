package store

import (
	"context"
	"database/sql"
	"maps"
)

type ProjectDefinitionSimulationInput struct {
	TemplateSimulationInput
	BaseProjectRevision int64               `json:"baseProjectRevision"`
	RoleDefaultBindings map[string][]string `json:"roleDefaultBindings,omitempty"`
}

type ProjectDefinitionSimulationResult struct {
	TemplateSimulationResult
	ProjectID            string `json:"projectId"`
	BaseProjectRevision  int64  `json:"baseProjectRevision"`
	RoleDefaultsRevision int64  `json:"roleDefaultsRevision"`
	RestoredFromRevision int64  `json:"restoredFromRevision,omitempty"`
}

func (s *Store) SimulateProjectDefinitionDraft(ctx context.Context, actor Principal, projectID string,
	input ProjectDefinitionSimulationInput) (ProjectDefinitionSimulationResult, error) {
	if input.BaseProjectRevision < 1 {
		return ProjectDefinitionSimulationResult{}, invalid("invalid_revision", "请提供有效的项目配置基础修订号")
	}
	if err := validateDefinitionSimulationInput(input.TemplateSimulationInput); err != nil {
		return ProjectDefinitionSimulationResult{}, err
	}
	if err := validateProjectSimulationRoleBindings(input.RoleDefaultBindings); err != nil {
		return ProjectDefinitionSimulationResult{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectDefinitionSimulationResult{}, err
	}
	defer tx.Rollback()
	current, err := requireConfigAdmin(ctx, tx, actor, projectID, false)
	if err != nil {
		return ProjectDefinitionSimulationResult{}, err
	}
	scope := configScope{tx: tx, tenant: actor.TenantID, project: projectID}
	draft, err := scope.requireProjectDefinitionDraft(ctx, current, input.DraftRevision, input.BaseProjectRevision)
	if err != nil {
		return ProjectDefinitionSimulationResult{}, err
	}
	result, err := scope.replayProjectDefinitionSimulation(ctx, draft, input)
	if err != nil {
		return ProjectDefinitionSimulationResult{}, err
	}
	return result, tx.Commit()
}

func validateProjectSimulationRoleBindings(bindings map[string][]string) error {
	if len(bindings) > maxProjectRoleDefaultBindings {
		return invalid("invalid_project_simulation_role_bindings", "最多可提交 200 个样例角色人员映射")
	}
	for key, members := range bindings {
		if !configIdentifier.MatchString(key) || members == nil || !validSpaceIDs(members, maxProjectRoleDefaultMembers) {
			return invalid("invalid_project_simulation_role_bindings", "样例角色映射键须有效，每个映射最多包含 50 个不同的样例成员")
		}
	}
	return nil
}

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
	release := SpaceRelease{Configuration: draft.Configuration}
	config := materializeProjectRelease(release)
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
		projectTemplateContents{config: config, release: &release}, sample, definitionSimulationOptions{roleDefaultBindings: roleBindings})
	if err != nil {
		return ProjectDefinitionSimulationResult{}, err
	}
	if result.NodeFlow != nil {
		result.NodeFlow.RecordID = "project-definition-simulation"
	}
	return ProjectDefinitionSimulationResult{TemplateSimulationResult: result, ProjectID: scope.project,
		BaseProjectRevision: draft.BaseProjectRevision, RoleDefaultsRevision: defaults.Revision, RestoredFromRevision: draft.RestoredFromRevision}, nil
}

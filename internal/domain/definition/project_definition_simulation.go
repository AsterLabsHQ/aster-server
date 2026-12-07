package definition

import (
	"context"
	"database/sql"
)

func (s *Service) SimulateProjectDefinitionDraft(ctx context.Context, actor Actor, projectID string,
	input ProjectDefinitionSimulationInput,
) (ProjectDefinitionSimulationResult, error) {
	runtime, err := s.requireConfigRuntime()
	if err != nil {
		return ProjectDefinitionSimulationResult{}, err
	}
	if input.BaseProjectRevision < 1 {
		return ProjectDefinitionSimulationResult{}, invalid("invalid_revision", "请提供有效的项目配置基础修订号")
	}
	if err := runtime.ValidateTemplateSimulationInput(input.TemplateSimulationInput); err != nil {
		return ProjectDefinitionSimulationResult{}, err
	}
	if err := validateProjectSimulationRoleBindings(input.RoleDefaultBindings); err != nil {
		return ProjectDefinitionSimulationResult{}, err
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (ProjectDefinitionSimulationResult, error) {
		current, _, err := manageProjectConfiguration(ctx, tx, actor, projectID, false)
		if err != nil {
			return ProjectDefinitionSimulationResult{}, err
		}
		scope := configScope{service: s, tx: tx, tenant: actor.TenantID(), project: projectID}
		draft, err := scope.requireProjectDefinitionDraft(ctx, current, input.DraftRevision, input.BaseProjectRevision)
		if err != nil {
			return ProjectDefinitionSimulationResult{}, err
		}
		var spaceID string
		if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`,
			scope.args()...).Scan(&spaceID); err != nil {
			return ProjectDefinitionSimulationResult{}, err
		}
		return runtime.SimulateProjectDefinition(ctx, tx, actor.TenantID(), projectID, spaceID, draft, input)
	})
}

func validateProjectSimulationRoleBindings(bindings map[string][]string) error {
	if len(bindings) > maxProjectRoleDefaultBindings {
		return invalid("invalid_project_simulation_role_bindings", "最多可提交 200 个样例角色人员映射")
	}
	for key, members := range bindings {
		if !configIdentifier.MatchString(key) || members == nil || !validDefinitionIDs(members, maxProjectRoleDefaultMembers) {
			return invalid("invalid_project_simulation_role_bindings", "样例角色映射键须有效，每个映射最多包含 50 个不同的样例成员")
		}
	}
	return nil
}

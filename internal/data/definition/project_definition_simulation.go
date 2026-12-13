package definition

import (
	"context"
	"database/sql"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
)

func (s *Service) SimulateProjectDefinitionDraft(ctx context.Context, actor definitionbiz.Actor, projectID string,
	input definitionbiz.ProjectDefinitionSimulationInput,
) (definitionbiz.ProjectDefinitionSimulationResult, error) {
	if input.BaseProjectRevision < 1 {
		return definitionbiz.ProjectDefinitionSimulationResult{}, invalid("invalid_revision", "请提供有效的项目配置基础修订号")
	}
	if err := configengine.ValidateTemplateSimulationInput(input.TemplateSimulationInput); err != nil {
		return definitionbiz.ProjectDefinitionSimulationResult{}, err
	}
	if err := validateProjectSimulationRoleBindings(input.RoleDefaultBindings); err != nil {
		return definitionbiz.ProjectDefinitionSimulationResult{}, err
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectDefinitionSimulationResult, error) {
		current, _, err := manageProjectConfiguration(ctx, tx, actor, projectID, false)
		if err != nil {
			return definitionbiz.ProjectDefinitionSimulationResult{}, err
		}
		scope := configScope{service: s, tx: tx, tenant: actor.TenantID(), project: projectID}
		draft, err := scope.requireProjectDefinitionDraft(ctx, current, input.DraftRevision, input.BaseProjectRevision)
		if err != nil {
			return definitionbiz.ProjectDefinitionSimulationResult{}, err
		}
		return simulateProjectDefinition(ctx, tx, actor.TenantID(), projectID, draft, input)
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

package configmodel

import (
	"regexp"
	"slices"

	"ones.local/backend/internal/platform/errs"
)

var planDraftConfigIdentifier = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

func validPlanDraftDefinitionIDs(ids []string, limit int) bool {
	if len(ids) > limit {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !planDraftConfigIdentifier.MatchString(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

// NormalizeProjectPlanDraftPermissions validates and sorts the role ID lists on
// a workflow's plan draft permission policy.
func NormalizeProjectPlanDraftPermissions(flow *ProjectNodeFlow) error {
	policy := flow.PlanDraftPermissions
	if policy == nil {
		return nil
	}
	if !validPlanDraftDefinitionIDs(policy.EditRoleIDs, 80) || !validPlanDraftDefinitionIDs(policy.PublishRoleIDs, 80) {
		return errs.Invalid("invalid_plan_draft_permissions", "计划表草稿权限须使用有效且不重复的流程角色")
	}
	flow.PlanDraftPermissions = &ProjectPlanDraftPermissions{
		EditRoleIDs:    slices.Sorted(slices.Values(policy.EditRoleIDs)),
		PublishRoleIDs: slices.Sorted(slices.Values(policy.PublishRoleIDs)),
	}
	return nil
}

// ValidateProjectPlanDraftRoles checks that every role referenced by policy is
// bound to the work-item type using the workflow.
func ValidateProjectPlanDraftRoles(policy *ProjectPlanDraftPermissions, boundRoles map[string]bool) error {
	if policy != nil && (!planDraftRolesAllowed(policy.EditRoleIDs, boundRoles) || !planDraftRolesAllowed(policy.PublishRoleIDs, boundRoles)) {
		return errs.Invalid("invalid_plan_draft_permissions", "计划表草稿角色须绑定到使用该流程的工作项类型")
	}
	return nil
}

// ValidateDefinedProjectPlanDraftRoles checks that every role referenced by
// policy exists in the project's defined role table.
func ValidateDefinedProjectPlanDraftRoles(policy *ProjectPlanDraftPermissions, roles map[string]ProjectRoleDefinition) error {
	if policy == nil {
		return nil
	}
	for _, roleIDs := range [][]string{policy.EditRoleIDs, policy.PublishRoleIDs} {
		if slices.ContainsFunc(roleIDs, func(id string) bool { return roles[id].ID == "" }) {
			return errs.Invalid("invalid_plan_draft_permissions", "计划表草稿权限引用了未定义的流程角色")
		}
	}
	return nil
}

func planDraftRolesAllowed(roleIDs []string, boundRoles map[string]bool) bool {
	return !slices.ContainsFunc(roleIDs, func(id string) bool { return !boundRoles[id] })
}

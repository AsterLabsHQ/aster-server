package store

import (
	"context"
	"net/http"
	"slices"
)

// A nil policy retains the ordinary plan permissions. An empty configured
// policy intentionally reserves editing and publishing for project admins.
type ProjectPlanDraftPermissions struct {
	EditRoleIDs    []string `json:"editRoleIds,omitempty"`
	PublishRoleIDs []string `json:"publishRoleIds,omitempty"`
}

func normalizeProjectPlanDraftPermissions(flow *ProjectNodeFlow) error {
	policy := flow.PlanDraftPermissions
	if policy == nil {
		return nil
	}
	if !validDefinitionIDs(policy.EditRoleIDs, 80) || !validDefinitionIDs(policy.PublishRoleIDs, 80) {
		return invalid("invalid_plan_draft_permissions", "计划表草稿权限须使用有效且不重复的流程角色")
	}
	flow.PlanDraftPermissions = &ProjectPlanDraftPermissions{
		EditRoleIDs: slices.Sorted(slices.Values(policy.EditRoleIDs)), PublishRoleIDs: slices.Sorted(slices.Values(policy.PublishRoleIDs)),
	}
	return nil
}

func validateProjectPlanDraftRoles(policy *ProjectPlanDraftPermissions, boundRoles map[string]bool) error {
	if policy != nil && (!planDraftRolesAllowed(policy.EditRoleIDs, boundRoles) || !planDraftRolesAllowed(policy.PublishRoleIDs, boundRoles)) {
		return invalid("invalid_plan_draft_permissions", "计划表草稿角色须绑定到使用该流程的工作项类型")
	}
	return nil
}

func validateDefinedProjectPlanDraftRoles(policy *ProjectPlanDraftPermissions, roles map[string]ProjectRoleDefinition) error {
	if policy == nil {
		return nil
	}
	for _, roleIDs := range [][]string{policy.EditRoleIDs, policy.PublishRoleIDs} {
		if slices.ContainsFunc(roleIDs, func(id string) bool { return roles[id].ID == "" }) {
			return invalid("invalid_plan_draft_permissions", "计划表草稿权限引用了未定义的流程角色")
		}
	}
	return nil
}

func planDraftRolesAllowed(roleIDs []string, boundRoles map[string]bool) bool {
	return !slices.ContainsFunc(roleIDs, func(id string) bool { return !boundRoles[id] })
}

func configuredRecordPlanDraftPermissions(flow *recordFlowSnapshot) *ProjectPlanDraftPermissions {
	if flow == nil || flow.NodeFlow == nil {
		return nil
	}
	return flow.NodeFlow.PlanDraftPermissions
}

// Callers must also check ordinary project and work item write permissions.
func recordPlanDraftPermissions(_ context.Context, access recordAccess, root Record, flow *recordFlowSnapshot) (canEdit, canPublish bool, err error) {
	policy := configuredRecordPlanDraftPermissions(flow)
	if policy == nil || access.admin {
		return true, true, nil
	}
	if access.actor.IsApplication() {
		return false, false, nil
	}
	isMemberOf := func(ids []string) bool {
		return slices.ContainsFunc(ids, func(id string) bool {
			return !slices.Contains(root.inactiveRoleIDs, id) && slices.Contains(root.RoleAssignments[id], access.memberID())
		})
	}
	canPublish = isMemberOf(policy.PublishRoleIDs)
	return canPublish || isMemberOf(policy.EditRoleIDs), canPublish, nil
}

func recordPlanDraftEditForbidden() error {
	return &Error{Status: http.StatusForbidden, Code: "record_plan_draft_edit_forbidden", Message: "当前身份无权编辑计划表草稿"}
}

func recordPlanDraftPublishForbidden() error {
	return &Error{Status: http.StatusForbidden, Code: "record_plan_draft_publish_forbidden", Message: "当前身份无权发布计划表变更"}
}

func requireRecordPlanLivePublication(ctx context.Context, access recordAccess, root Record, flow *recordFlowSnapshot) error {
	_, canPublish, err := recordPlanDraftPermissions(ctx, access, root, flow)
	if err == nil && !canPublish {
		return recordPlanDraftPublishForbidden()
	}
	return err
}

func requirePinnedRecordPlanLivePublication(ctx context.Context, access recordAccess, root Record) error {
	if !root.HasNodeFlow || access.admin {
		return nil
	}
	flow, err := recordNodeFlow(ctx, access.tx, access.actor.TenantID, access.projectID, root.ID)
	if err != nil {
		return err
	}
	return requireRecordPlanLivePublication(ctx, access, root, flow)
}

// Changing a task's schedule from its detail form also changes each containing
// live plan. Check configured policies anywhere in its ownership hierarchy.
func requireRecordSchedulePublication(ctx context.Context, access recordAccess, record Record) error {
	if access.admin {
		return nil
	}
	if err := requirePinnedRecordPlanLivePublication(ctx, access, record); err != nil {
		return err
	}
	if record.OwnerID == "" {
		return nil
	}
	actor, projectID, tx := access.actor, access.projectID, access.tx
	parents, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `WITH RECURSIVE parents(id,owner_id) AS (
		SELECT t.id,t.owner_id FROM tasks t WHERE (t.tenant_id,t.project_id,t.id)=($1,$2,$3)
		UNION
		SELECT r.id,t.owner_id
		FROM parents p JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,p.owner_id)
		LEFT JOIN tasks t ON (t.tenant_id,t.project_id,t.id)=(r.tenant_id,r.project_id,r.id)
		WHERE r.archived_at IS NULL
	)
	SELECT r.id FROM parents p JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,p.id)
	JOIN project_record_flows f ON (f.tenant_id,f.project_id,f.config_revision,f.type_id,f.flow_key)
		=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
	WHERE r.id<>$3 AND jsonb_typeof(f.snapshot #> '{nodeFlow,planDraftPermissions}')='object'`, actor.TenantID, projectID, record.ID)
	if err != nil {
		return err
	}
	for _, id := range parents {
		parent, err := findRecord(ctx, tx, actor.TenantID, projectID, id)
		if err != nil {
			return err
		}
		if err := requirePinnedRecordPlanLivePublication(ctx, access, parent); err != nil {
			return err
		}
	}
	return nil
}

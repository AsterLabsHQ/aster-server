package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

type recordActionAccess struct {
	policy          WorkItemActionPolicy
	creatorMemberID string
}

const actorRecordActionRolesSQL = `COALESCE((SELECT jsonb_agg(assignment.role_id) FROM record_role_assignments assignment
	WHERE (assignment.tenant_id, assignment.project_id, assignment.record_id, assignment.member_id)
		= (r.tenant_id, r.project_id, r.id, $4)), '[]'::jsonb)`

const workItemTypeDisabledCode = "work_item_type_disabled"

func workItemTypeDisabled() error {
	return conflict(workItemTypeDisabledCode, "此工作项类型已停用，无法新建工作项")
}

func (access recordAccess) loadCreatableRecordType(ctx context.Context, typeID string, lockGroups bool) (bool, []byte, error) {
	var isTask, disabled bool
	var visibility string
	var workflow, raw, rawGroups []byte
	err := access.tx.QueryRowContext(ctx, `SELECT is_task, disabled, workflow, visibility, action_policy, to_jsonb(read_group_ids) FROM entity_types
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3`, access.actor.TenantID, access.projectID, typeID).
		Scan(&isTask, &disabled, &workflow, &visibility, &raw, &rawGroups)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil, invalid("unknown_type", "请选择当前项目的工作项类型")
	}
	if err != nil {
		return false, nil, err
	}
	if access.actor.IsApplication() && visibility == participantsRecordVisibility {
		return false, nil, &Error{Code: "record_type_access_forbidden", Message: "应用不能创建仅对参与人员可见的工作项", Status: 403}
	}
	var groups []string
	if err := json.Unmarshal(rawGroups, &groups); err != nil {
		return false, nil, err
	}
	allowed, err := access.canReadTypeGroups(ctx, groups, lockGroups)
	if err != nil {
		return false, nil, err
	}
	if !allowed {
		return false, nil, &Error{Code: "record_type_access_forbidden", Message: "当前身份无法访问此工作项类型", Status: 403}
	}
	if !access.admin && len(raw) != 0 {
		var action recordActionAccess
		if err := json.Unmarshal(raw, &action.policy); err != nil {
			return false, nil, err
		}
		if err := action.require(ctx, access, Record{}, action.policy.Create, lockGroups); err != nil {
			return false, nil, err
		}
	}
	if disabled {
		return false, nil, workItemTypeDisabled()
	}
	return isTask, workflow, nil
}

// The current project policy applies even to records that retain an older workflow.
func (access recordAccess) loadRecordActionAccess(ctx context.Context, recordID string) (recordActionAccess, error) {
	if access.admin {
		return recordActionAccess{}, nil
	}
	return access.loadCurrentRecordActionAccess(ctx, recordID)
}

func (access recordAccess) loadCurrentRecordActionAccess(ctx context.Context, recordID string) (recordActionAccess, error) {
	var action recordActionAccess
	var raw []byte
	err := access.tx.QueryRowContext(ctx, `SELECT kind.action_policy, COALESCE(r.created_by_member_id, '')
		FROM records r JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE r.tenant_id=$1 AND r.project_id=$2 AND r.id=$3`, access.actor.TenantID, access.projectID, recordID).
		Scan(&raw, &action.creatorMemberID)
	if err == nil && len(raw) != 0 {
		err = json.Unmarshal(raw, &action.policy)
	}
	return action, err
}

func (action recordActionAccess) require(ctx context.Context, access recordAccess, record Record, rule *WorkItemActionRule, lockGroups bool) error {
	allowed, err := action.allows(ctx, access, record, rule, lockGroups)
	if err != nil {
		return err
	}
	if !allowed {
		return recordActionForbidden()
	}
	return nil
}

func (action recordActionAccess) allows(ctx context.Context, access recordAccess, record Record, rule *WorkItemActionRule, lockGroups bool) (bool, error) {
	return action.allowsAction(ctx, access, record, rule, lockGroups, false)
}

func (action recordActionAccess) allowsExport(ctx context.Context, access recordAccess, record Record) (bool, error) {
	return action.allowsAction(ctx, access, record, action.policy.Export, false, true)
}

// This grant is evaluated only after the current work-item visibility check.
func (access recordAccess) allowsTeamWorkload(ctx context.Context, record Record) (bool, error) {
	if access.actor.IsApplication() {
		return false, nil
	}
	action, err := access.loadCurrentRecordActionAccess(ctx, record.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return action.allowsExplicitMemberRead(ctx, access, record, action.policy.TeamWorkload)
}

func (action recordActionAccess) allowsExplicitMemberRead(ctx context.Context, access recordAccess, record Record,
	rule *WorkItemActionRule,
) (bool, error) {
	return action.allowsExplicitMemberReadWithGroups(access, record, rule, func(groups []string) (bool, error) {
		return matchesPermissionGroup(ctx, access.tx, access.actor, permissionGroupScope{projectID: access.projectID}, groups, false)
	})
}

func (action recordActionAccess) allowsExplicitMemberReadWithGroups(access recordAccess, record Record,
	rule *WorkItemActionRule, matchGroups func([]string) (bool, error),
) (bool, error) {
	if rule == nil || access.actor.IsApplication() {
		return false, nil
	}
	return action.allowsActionWithGroups(access, record, rule, true, matchGroups)
}

func (action recordActionAccess) allowsAction(ctx context.Context, access recordAccess, record Record, rule *WorkItemActionRule, lockGroups, viewerGroups bool) (bool, error) {
	return action.allowsActionWithGroups(access, record, rule, viewerGroups, func(groups []string) (bool, error) {
		return matchesPermissionGroup(ctx, access.tx, access.actor, permissionGroupScope{projectID: access.projectID}, groups, lockGroups)
	})
}

func (action recordActionAccess) allowsActionWithGroups(access recordAccess, record Record, rule *WorkItemActionRule, viewerGroups bool, matchGroups func([]string) (bool, error)) (bool, error) {
	if access.admin || rule == nil {
		return true, nil
	}
	if access.actor.IsApplication() {
		return rule.Applications, nil
	}
	memberID := access.actor.MemberID
	if memberID == "" {
		return false, nil
	}
	if (rule.ProjectEditors && access.projectEditor) || (rule.Creator && action.creatorMemberID == memberID) ||
		(rule.Assignees && slices.Contains(record.AssigneeIDs, memberID)) ||
		slices.ContainsFunc(rule.RoleIDs, func(roleID string) bool { return slices.Contains(record.RoleAssignments[roleID], memberID) }) {
		return true, nil
	}
	if !access.projectEditor && !viewerGroups {
		return false, nil
	}
	return matchGroups(rule.GroupIDs)
}

// recordMemberActionGrantSQL projects a member rule after the caller checks
// record visibility, the rule's default and any administrator or app grant.
// Like member read actions in Go, the group selector also accepts viewers.
func recordMemberActionGrantSQL(recordAlias, rule, member, editor string) string {
	groupIDs := `ARRAY(SELECT requested.value #>> '{}' FROM jsonb_array_elements(
		CASE WHEN jsonb_typeof(` + rule + `->'groupIds')='array' THEN ` + rule + `->'groupIds' ELSE '[]'::jsonb END
	) requested(value) WHERE jsonb_typeof(requested.value)='string')`
	groupGrant := activePermissionGroupSQL(recordAlias+".tenant_id", recordAlias+".project_id", member, groupIDs)
	return recordMemberActionGrantWithGroupsSQL(recordAlias, rule, member, editor, groupGrant)
}

func recordMemberActionGrantWithGroupsSQL(recordAlias, rule, member, editor, groupGrant string) string {
	roleGrant := recordRoleGrantSQL(recordAlias, member, `(`+rule+`->'roleIds') ? role_grant.role_id`)
	return fmt.Sprintf(`(NULLIF((%[3]s)::text,'') IS NOT NULL AND COALESCE((
		(%[2]s->'projectEditors'='true'::jsonb AND (%[4]s)::boolean)
		OR (%[2]s->'creator'='true'::jsonb AND %[1]s.created_by_member_id=%[3]s)
		OR (%[2]s->'assignees'='true'::jsonb AND EXISTS (
			SELECT 1 FROM record_assignees action_assignee
			WHERE (action_assignee.tenant_id,action_assignee.project_id,action_assignee.record_id,action_assignee.member_id)
			=(%[1]s.tenant_id,%[1]s.project_id,%[1]s.id,%[3]s)))
		OR (jsonb_typeof(%[2]s->'roleIds')='array' AND %[6]s)
		OR %[5]s
	), false))`, recordAlias, rule, member, editor, groupGrant, roleGrant)
}

func matchesPermissionGroup(ctx context.Context, tx *sql.Tx, actor Principal, scope permissionGroupScope, ids []string, lock bool) (bool, error) {
	if actor.IsApplication() || actor.MemberID == "" || len(ids) == 0 {
		return false, nil
	}
	const matchGroups = ` FROM tenant_permission_groups g
		WHERE g.tenant_id = $1 AND g.id = ANY($2::text[]) AND g.active
		AND permission_group_space_allows(g.tenant_id, g.space_id, NULLIF($4, ''), NULLIF($5, ''), $3)
		AND EXISTS (
			SELECT 1 FROM tenant_permission_group_effective_members gm
			JOIN tenant_members tm ON (tm.tenant_id, tm.id) = (gm.tenant_id, gm.member_id)
			WHERE (gm.tenant_id, gm.group_id, gm.member_id) = (g.tenant_id, g.id, $3)
			AND tm.disabled_at IS NULL)`
	if lock {
		// Recheck membership in a new statement after waiting for a group writer.
		locked, err := queryRows(ctx, tx, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		}, `SELECT g.id`+matchGroups+` ORDER BY g.id FOR SHARE OF g`, actor.TenantID, ids, actor.MemberID, scope.projectID, scope.spaceID)
		if err != nil || len(locked) == 0 {
			return false, err
		}
		ids = locked
	}
	var matches bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1`+matchGroups+`)`, actor.TenantID, ids, actor.MemberID, scope.projectID, scope.spaceID).Scan(&matches)
	return matches, err
}

func recordActionForbidden() error {
	return &Error{Code: "record_action_forbidden", Message: "当前身份没有此工作项类型的操作权限", Status: 403}
}

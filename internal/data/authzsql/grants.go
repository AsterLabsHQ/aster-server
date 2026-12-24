package authzsql

import "fmt"

// GroupIDs represents a typed source of permission-group IDs.
type GroupIDs struct{ value Value }

func GroupIDsColumn(alias Alias) GroupIDs {
	return GroupIDs{value: Column(alias, "read_group_ids")}
}

// UnqualifiedGroupIDsColumn requires an unambiguous read_group_ids column.
func UnqualifiedGroupIDsColumn() GroupIDs {
	return GroupIDs{value: Value{text: "read_group_ids"}}
}

// OneGroupID makes an array from a single permission-group reference.
func OneGroupID(group Value) GroupIDs {
	return GroupIDs{value: Value{text: "ARRAY[" + group.sql() + "]", alias: group.alias}}
}

// ActionGroupIDs projects only string group IDs in a member action rule.
func ActionGroupIDs(rule Rule) GroupIDs {
	preventShadow(rule.reference.alias, "requested")
	ruleSQL := rule.SQL()
	return GroupIDs{value: Value{alias: rule.reference.alias, text: `ARRAY(SELECT requested.value #>> '{}' FROM jsonb_array_elements(
		CASE WHEN jsonb_typeof(` + ruleSQL + `->'groupIds')='array' THEN ` + ruleSQL + `->'groupIds' ELSE '[]'::jsonb END
	) requested(value) WHERE jsonb_typeof(requested.value)='string')`}}
}

// CandidateActionGroupIDs preserves the cross-space picker's text projection
// of group IDs. Actual writes validate the current action rule again.
func CandidateActionGroupIDs(rule Rule) GroupIDs {
	ruleSQL := rule.SQL()
	return GroupIDs{value: Value{alias: rule.reference.alias, text: `ARRAY(SELECT jsonb_array_elements_text(
		CASE WHEN jsonb_typeof(` + ruleSQL + `->'groupIds') = 'array' THEN ` + ruleSQL + `->'groupIds' ELSE '[]'::jsonb END))`}}
}

// ActivePermissionGroup requires an active group, live effective membership,
// and the scope permitted by the group's space binding.
func ActivePermissionGroup(tenant, project, member Value, groups GroupIDs) string {
	for _, source := range [...]Value{tenant, project, member, groups.value} {
		preventShadow(source.alias, "access_group", "access_group_member", "access_member")
	}
	return fmt.Sprintf(`(NULLIF((%[3]s)::text, '') IS NOT NULL AND EXISTS (
		SELECT 1 FROM tenant_permission_groups access_group
		JOIN tenant_permission_group_effective_members access_group_member
			ON (access_group_member.tenant_id, access_group_member.group_id) = (access_group.tenant_id, access_group.id)
		JOIN tenant_members access_member
			ON (access_member.tenant_id, access_member.id) = (access_group_member.tenant_id, access_group_member.member_id)
		WHERE access_group.tenant_id = %[1]s AND access_group_member.member_id = (%[3]s)::text
			AND access_group.active AND access_member.disabled_at IS NULL
			AND access_group.id = ANY(%[4]s)
			AND permission_group_space_allows(access_group.tenant_id, access_group.space_id,
				%[2]s, NULL, access_group_member.member_id)))`, tenant.sql(), project.sql(), member.sql(), groups.value.sql())
}

// ExportAllowed applies the export rule of the record's type. The candidate
// query must already constrain the record to visible rows. editor tells whether
// the member can edit the project.
func ExportAllowed(record Alias, member, admin, application, editor Value) string {
	for _, alias := range [...]Alias{record, member.alias, admin.alias, application.alias, editor.alias} {
		preventShadow(alias, "export_type", "action_assignee")
	}
	rule := ActionPolicy(Table("export_type"), Export).Parenthesized()
	groupGrant := ActivePermissionGroup(Column(record, "tenant_id"), Column(record, "project_id"), member, ActionGroupIDs(rule))
	return fmt.Sprintf(`((%[3]s)::boolean OR EXISTS (
		SELECT 1 FROM entity_types export_type
		WHERE (export_type.tenant_id, export_type.project_id, export_type.id) = (%[1]s.tenant_id, %[1]s.project_id, %[1]s.type_id)
		  AND (NULLIF(%[6]s, 'null'::jsonb) IS NULL
		    OR CASE WHEN (%[4]s)::boolean THEN %[6]s->'applications' = 'true'::jsonb
		    ELSE (NULLIF((%[2]s)::text, '') IS NOT NULL AND COALESCE((
		      (%[6]s->'projectEditors' = 'true'::jsonb AND (%[5]s)::boolean)
		      OR (%[6]s->'creator' = 'true'::jsonb AND %[1]s.created_by_member_id = (%[2]s)::text)
		      OR (%[6]s->'assignees' = 'true'::jsonb AND EXISTS (
		        SELECT 1 FROM record_assignees action_assignee
		        WHERE (action_assignee.tenant_id, action_assignee.project_id, action_assignee.record_id, action_assignee.member_id)
		          = (%[1]s.tenant_id, %[1]s.project_id, %[1]s.id, (%[2]s)::text)))
		      OR (jsonb_typeof(%[6]s->'roleIds') = 'array' AND %[7]s)
		      OR %[8]s
		    ), false)) END)))`, record.sql(), member.sql(), admin.sql(), application.sql(), editor.sql(), rule.SQL(),
		ActionRoleGrant(record, member, rule), groupGrant)
}

// ActionRoleGrant matches an assigned role mentioned in a current action rule.
// The calling action predicate still checks the rule and its JSON value type.
func ActionRoleGrant(record Alias, member Value, rule Rule) string {
	return recordRoleGrant(record, member, Value{
		text: "(" + rule.SQL() + "->'roleIds') ? role_grant.role_id", alias: rule.reference.alias,
	})
}

func recordRoleGrant(record Alias, member, condition Value) string {
	preventShadow(record, "role_grant")
	preventShadow(member.alias, "role_grant")
	preventShadow(condition.alias, "role_grant")
	return fmt.Sprintf(`EXISTS (
		SELECT 1 FROM record_role_assignments role_grant
		WHERE (role_grant.tenant_id, role_grant.project_id, role_grant.record_id, role_grant.member_id)
			= (%[1]s.tenant_id, %[1]s.project_id, %[1]s.id, (%[2]s)::text)
			AND (%[3]s))`, record.sql(), member.sql(), condition.sql())
}

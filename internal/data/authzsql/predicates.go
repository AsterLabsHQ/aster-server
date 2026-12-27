package authzsql

import "fmt"

// Lifecycle selects which retained work-item rows the predicate may read.
type Lifecycle uint8

const (
	Active Lifecycle = iota + 1
	NotDeleted
	Deleted
	Historical // Retained rows still require the current audience decision.
)

func RecordLifecycle(record Alias, lifecycle Lifecycle) string {
	alias := record.sql()
	switch lifecycle {
	case Active:
		return alias + ".deleted_at IS NULL AND " + alias + ".archived_at IS NULL"
	case NotDeleted:
		return alias + ".deleted_at IS NULL"
	case Deleted:
		return alias + ".deleted_at IS NOT NULL"
	case Historical:
		return "true"
	default:
		return "false"
	}
}

// RowVisible requires the current record audience. The candidate query must
// already constrain the record to the authorized tenant and project scope.
func RowVisible(record Alias, member, admin Value, lifecycle Lifecycle) string {
	preventShadow(record, "visibility_type")
	preventShadow(member.alias, "visibility_type")
	audience := fmt.Sprintf(`(COALESCE((%[2]s), false) OR EXISTS (
		SELECT 1 FROM entity_types visibility_type
		WHERE (visibility_type.tenant_id, visibility_type.project_id, visibility_type.id)
			= (%[1]s.tenant_id, %[1]s.project_id, %[1]s.type_id)
		AND %[3]s))`, record.sql(), admin.sql(), TypeVisible(record, Table("visibility_type"), member))
	if lifecycle == Historical {
		return audience
	}
	return "(" + RecordLifecycle(record, lifecycle) + " AND " + audience + ")"
}

// TypeVisible applies the type's group, participant and audience restrictions.
// The caller must join the record's type in the same tenant and project.
func TypeVisible(record, entityType Alias, member Value) string {
	groupGrant := ActivePermissionGroup(Column(record, "tenant_id"), Column(record, "project_id"), member,
		GroupIDsColumn(entityType))
	return fmt.Sprintf(`((cardinality(%[2]s.read_group_ids) = 0 OR %[4]s)
		AND (%[2]s.visibility = 'project' OR project_record_is_participant(
			%[1]s.tenant_id, %[1]s.project_id, %[1]s.id, %[1]s.created_by_member_id, (%[3]s)::text))
		AND %[5]s)`, record.sql(), entityType.sql(), member.sql(), groupGrant,
		TypeAudience(record, entityType, member))
}

// TypeAudience applies the type's configured row-audience rules.
func TypeAudience(record, entityType Alias, member Value) string {
	return fmt.Sprintf(`(%[2]s.visibility_rules = '[]'::jsonb OR project_record_audience_allows(
		%[1]s.tenant_id, %[1]s.project_id, %[1]s.id, %[1]s.created_by_member_id,
		%[1]s.attributes, %[2]s.visibility_rules, (%[3]s)::text))`, record.sql(), entityType.sql(), member.sql())
}

// PublicAudience tests a joined current type's public audience. The caller
// must join the record's type in the same tenant and project.
func PublicAudience(record, entityType Alias) string {
	preventShadow(record, "public_rule")
	preventShadow(entityType, "public_rule")
	return fmt.Sprintf(`(project_public_record_type_allows(%[2]s.visibility, %[2]s.read_group_ids)
        AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(%[2]s.visibility_rules) AS public_rule(rule)
            WHERE project_record_visibility_rule_matches(%[1]s.attributes, public_rule.rule)))`, record.sql(), entityType.sql())
}

// PublicRowVisible is used for shared projections with a public read audience.
func PublicRowVisible(record Alias, lifecycle Lifecycle) string {
	preventShadow(record, "public_kind")
	alias := record.sql()
	return fmt.Sprintf(`(%s AND EXISTS (
		SELECT 1 FROM entity_types public_kind
		WHERE (public_kind.tenant_id, public_kind.project_id, public_kind.id) =
			(%s.tenant_id, %s.project_id, %s.type_id)
		AND %s))`, RecordLifecycle(record, lifecycle), alias, alias, alias,
		PublicAudience(record, Table("public_kind")))
}

// FieldReadable tests read permissions for a field of an already visible
// record. Use the same predicate for filtering and value projection.
func FieldReadable(record, field Alias, member, admin Value) string {
	groupGrant := ActivePermissionGroup(Column(record, "tenant_id"), Column(record, "project_id"), member, GroupIDsColumn(field))
	roleGrant := recordRoleGrant(record, member, Value{
		text: "role_grant.role_id = ANY(" + Column(field, "read_role_ids").sql() + ")", alias: field,
	})
	return fmt.Sprintf(`((%[3]s)::boolean OR (cardinality(%[1]s.read_role_ids) = 0 AND cardinality(%[1]s.read_group_ids) = 0)
		OR %[4]s OR (NULLIF((%[2]s)::text, '') IS NOT NULL AND %[5]s))`, field.sql(), member.sql(), admin.sql(), groupGrant, roleGrant)
}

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
	participant := fmt.Sprintf(`project_record_is_participant(
			%[1]s.tenant_id, %[1]s.project_id, %[1]s.id, %[1]s.created_by_member_id, (%[2]s)::text)`,
		record.sql(), member.sql())
	return typeVisible(record, entityType, member, participant)
}

// TypeVisibleWithParticipantSet is for scans of many records for one tenant
// and viewer. The caller must bind that tenant on the records and join the
// current type on tenant, project and type ID. As in project_record_is_participant,
// creators, assignees and role holders qualify. IN preserves one result per
// record even if a viewer has several roles and a direct assignment.
func TypeVisibleWithParticipantSet(record, entityType Alias, tenant, member Value) string {
	for _, operand := range [...]Value{tenant, member} {
		preventShadow(operand.alias, "participant_assignee", "participant_role")
	}
	participant := fmt.Sprintf(`(NULLIF((%[3]s)::text, '') IS NOT NULL AND (
		COALESCE(%[1]s.created_by_member_id = (%[3]s)::text, false)
		OR (%[1]s.tenant_id, %[1]s.project_id, %[1]s.id) IN (
			SELECT tenant_id, project_id, record_id FROM record_assignees participant_assignee
			WHERE tenant_id = %[2]s AND member_id = (%[3]s)::text
			UNION ALL
			SELECT tenant_id, project_id, record_id FROM record_role_assignments participant_role
			WHERE tenant_id = %[2]s AND member_id = (%[3]s)::text
		)))`, record.sql(), tenant.sql(), member.sql())
	return typeVisible(record, entityType, member, participant)
}

func typeVisible(record, entityType Alias, member Value, participant string) string {
	groupGrant := ActivePermissionGroup(Column(record, "tenant_id"), Column(record, "project_id"), member,
		GroupIDsColumn(entityType))
	return fmt.Sprintf(`((cardinality(%[1]s.read_group_ids) = 0 OR %[2]s)
		AND (%[1]s.visibility = 'project' OR %[3]s)
		AND %[4]s)`, entityType.sql(), groupGrant, participant,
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
	return fmt.Sprintf(`project_public_record_allows(
		%[1]s.tenant_id, %[1]s.project_id, %[1]s.id, %[1]s.created_by_member_id,
		%[1]s.attributes, %[2]s.visibility, %[2]s.read_group_ids, %[2]s.visibility_rules)`, record.sql(), entityType.sql())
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

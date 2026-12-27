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

// VisibleSprintID projects the published relation in either direction. The
// caller supplies the item row whose visible sprint is requested.
func VisibleSprintID(record Alias, member, admin Value) string {
	return fmt.Sprintf(`COALESCE((
		SELECT sprint.id::text
		FROM record_links membership
		JOIN records sprint ON (sprint.tenant_id,sprint.project_id,sprint.id) =
			(membership.tenant_id,membership.project_id,
			 CASE WHEN membership.source_id=%[1]s.id THEN membership.target_id ELSE membership.source_id END)
		JOIN projects project ON (project.tenant_id,project.id)=(sprint.tenant_id,sprint.project_id)
		JOIN project_config_revisions config ON (config.tenant_id,config.project_id,config.revision)=
			(project.tenant_id,project.id,project.current_config_revision)
		WHERE (membership.tenant_id,membership.project_id)=(%[1]s.tenant_id,%[1]s.project_id)
		  AND (membership.source_id=%[1]s.id OR membership.target_id=%[1]s.id)
		  AND EXISTS (SELECT 1 FROM jsonb_array_elements(config.definition->'types') AS kind(def)
			WHERE kind.def->>'id'=sprint.type_id AND (kind.def#>'{sprint,itemRelationIds}') ? membership.relation_id)
		  AND %[2]s
		LIMIT 1), '')`, record.sql(), RowVisible(Table("sprint"), member, admin, Active))
}

// SprintRevision includes the current membership and visible link clocks.
// Filtering the clocks by the same endpoint predicate avoids exposing moves
// between sprints the actor cannot read.
func SprintRevision(record Alias, member, admin Value) string {
	return fmt.Sprintf(`jsonb_build_array(%[1]s,(
		SELECT jsonb_agg(jsonb_build_array(c.sprint_id,c.generation) ORDER BY c.sprint_id)
		FROM record_sprint_clocks c JOIN records sprint ON
			(sprint.tenant_id,sprint.project_id,sprint.id)=(c.tenant_id,c.project_id,c.sprint_id)
		WHERE (c.tenant_id,c.project_id,c.record_id)=(%[2]s.tenant_id,%[2]s.project_id,%[2]s.id)
		AND %[3]s
	))`, VisibleSprintID(record, member, admin), record.sql(), RowVisible(Table("sprint"), member, admin, Active))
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

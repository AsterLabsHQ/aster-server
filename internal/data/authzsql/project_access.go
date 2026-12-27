package authzsql

// TenantMemberActiveSQL checks that tenant member ($1, $2) is enabled and, when
// backed by a global user account, that user account is active.
const TenantMemberActiveSQL = `EXISTS (SELECT 1 FROM tenant_members m LEFT JOIN users u ON u.id = m.user_id
	WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL AND (m.user_id IS NULL OR u.status = 'active'))`

// ProjectRowColumns selects the canonical project columns aliased as p.
const ProjectRowColumns = `p.id, p.name, p.space_id, p.template_id, p.template_revision, p.lifecycle_revision`

// ProjectRoleAccessReadSQL loads the project's config revision and member role
// for active tenant member $2 in active project ($1, $3).
const ProjectRoleAccessReadSQL = `SELECT COALESCE(p.current_config_revision, 0), m.role
	FROM projects p
	JOIN project_members m ON (m.tenant_id, m.project_id) = (p.tenant_id, p.id)
	WHERE p.tenant_id = $1 AND p.id = $3 AND project_scope_is_active(p.tenant_id, p.id)
	AND m.member_id = $2 AND ` + TenantMemberActiveSQL

// ProjectRoleAccessLockSQL locks project p and project_members m for serialized mutations.
const ProjectRoleAccessLockSQL = ProjectRoleAccessReadSQL + ` FOR UPDATE OF p, m`

// ProjectRoleAccessShareSQL stabilizes configuration and membership without serializing peer record writes.
const ProjectRoleAccessShareSQL = ProjectRoleAccessReadSQL + ` FOR SHARE OF p, m`

// ProjectRoleAccessWithProjectReadSQL loads full ProjectRowColumns, config revision, and role.
const ProjectRoleAccessWithProjectReadSQL = `SELECT ` + ProjectRowColumns + `, COALESCE(p.current_config_revision, 0), m.role
	FROM projects p
	JOIN project_members m ON (m.tenant_id, m.project_id) = (p.tenant_id, p.id)
	WHERE p.tenant_id = $1 AND p.id = $3 AND project_scope_is_active(p.tenant_id, p.id)
	AND m.member_id = $2 AND ` + TenantMemberActiveSQL

// ProjectRoleAccessWithProjectLockSQL locks project p and project_members m while loading full ProjectRowColumns.
const ProjectRoleAccessWithProjectLockSQL = ProjectRoleAccessWithProjectReadSQL + ` FOR UPDATE OF p, m`

// ProjectScopeAndMemberActiveSQL re-checks scope and member liveness after acquiring a row lock.
const ProjectScopeAndMemberActiveSQL = `SELECT project_scope_is_active($1, $3) AND ` + TenantMemberActiveSQL

// AccessibleProjectsMemberCTE projects active published projects reachable by member $2 in tenant $1.
const AccessibleProjectsMemberCTE = `accessible_projects AS NOT MATERIALIZED (
	SELECT p.id, p.name, p.space_id, p.current_config_revision, m.role = 'admin' AS admin, m.role IN ('admin', 'editor') AS editor
	FROM active_projects p JOIN project_members m ON (m.tenant_id, m.project_id) = (p.tenant_id, p.id)
	WHERE p.tenant_id = $1 AND m.member_id = $2 AND p.current_config_revision IS NOT NULL)`

// AccessibleProjectsAppCTE projects active published projects granted to installation $2 in tenant $1.
const AccessibleProjectsAppCTE = `accessible_projects AS NOT MATERIALIZED (
	SELECT p.id, p.name, p.space_id, p.current_config_revision, false AS admin, g.role = 'editor' AS editor
	FROM active_projects p JOIN application_project_grants g ON (g.tenant_id, g.project_id) = (p.tenant_id, p.id)
	WHERE p.tenant_id = $1 AND g.installation_id = $2 AND p.current_config_revision IS NOT NULL)`

const activeFieldPolicies = `SELECT id, to_jsonb(read_role_ids) AS read_roles, to_jsonb(write_role_ids) AS write_roles,
	to_jsonb(read_group_ids) AS read_groups, to_jsonb(write_group_ids) AS write_groups
	`

// ActiveFieldPoliciesSQL selects current field read/write policies from field_defs without scanning history.
const ActiveFieldPoliciesSQL = activeFieldPolicies + `FROM field_defs WHERE tenant_id = $1 AND project_id = $2 AND type_id = $3`
const BatchFieldPoliciesSQL = activeFieldPolicies + `, type_id FROM field_defs
	WHERE tenant_id = $1 AND project_id = $2 AND type_id = ANY($3::text[])`

const retiredFieldPolicies = `SELECT DISTINCT ON (field->>'id') field->>'id' AS id,
	COALESCE(field->'readRoleIds', '[]'::jsonb) AS read_roles, COALESCE(field->'writeRoleIds', '[]'::jsonb) AS write_roles,
	COALESCE(field->'readGroupIds', '[]'::jsonb) AS read_groups, COALESCE(field->'writeGroupIds', '[]'::jsonb) AS write_groups
	FROM project_config_revisions config
	CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(config.snapshot->'types') = 'array'
		THEN config.snapshot->'types' ELSE '[]'::jsonb END) kind
	CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(kind.value->'fields') = 'array'
		THEN kind.value->'fields' ELSE '[]'::jsonb END) field
	WHERE config.tenant_id = $1 AND config.project_id = $2 AND kind.value->>'id' = `

// RetiredFieldPoliciesForIDsSQL looks up the latest historical policies only for the requested retired field IDs ($4).
const RetiredFieldPoliciesForIDsSQL = retiredFieldPolicies + `$3 AND field->>'id' = ANY($4::text[])
	ORDER BY field->>'id', config.revision DESC`

const BatchRetiredFieldPoliciesSQL = `SELECT policy.*, wanted.type_id
	FROM jsonb_each($3::jsonb) AS wanted(type_id, ids)
	CROSS JOIN LATERAL (` + retiredFieldPolicies + `wanted.type_id AND wanted.ids ? (field->>'id')
	ORDER BY field->>'id', config.revision DESC) policy`

// AllEffectiveFieldPoliciesSQL loads active policies and all retired field policies for permission preview.
const AllEffectiveFieldPoliciesSQL = `WITH active AS MATERIALIZED (
	` + ActiveFieldPoliciesSQL + `
), retired AS (
	SELECT DISTINCT ON (field->>'id') field->>'id' AS id,
		COALESCE(field->'readRoleIds', '[]'::jsonb) AS read_roles, COALESCE(field->'writeRoleIds', '[]'::jsonb) AS write_roles,
		COALESCE(field->'readGroupIds', '[]'::jsonb) AS read_groups, COALESCE(field->'writeGroupIds', '[]'::jsonb) AS write_groups
	FROM project_config_revisions config
	CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(config.snapshot->'types') = 'array'
		THEN config.snapshot->'types' ELSE '[]'::jsonb END) kind
	CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(kind.value->'fields') = 'array'
		THEN kind.value->'fields' ELSE '[]'::jsonb END) field
	WHERE config.tenant_id = $1 AND config.project_id = $2 AND kind.value->>'id' = $3 AND field->>'id' IS NOT NULL
	AND NOT EXISTS (SELECT 1 FROM active WHERE id = field->>'id')
	ORDER BY field->>'id', config.revision DESC
)
SELECT id, read_roles, write_roles, read_groups, write_groups FROM active
UNION ALL SELECT id, read_roles, write_roles, read_groups, write_groups FROM retired`

package store

import "context"

// Serialize group changes with scoped saves before reading the draft or its
// endpoints. A replacement can remove an existing endpoint without naming it,
// so the lock set comes from current project policies instead of draft content.
func (access recordAccess) lockPlanDraftPermissionGroups(ctx context.Context) error {
	if access.admin || access.actor.IsApplication() {
		return nil
	}
	groups, err := queryRows(ctx, access.tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `WITH project_types AS (
		SELECT read_group_ids, visibility_rules, action_policy FROM entity_types
		WHERE (tenant_id,project_id)=($1,$2)
	)
	SELECT unnest(read_group_ids) FROM project_types
	UNION
	SELECT grant_entry.id FROM project_types kind
	CROSS JOIN LATERAL jsonb_array_elements(kind.visibility_rules) AS rules(rule)
	CROSS JOIN LATERAL jsonb_array_elements_text(COALESCE(rules.rule->'groupIds', '[]'::jsonb)) AS grant_entry(id)
	UNION
	SELECT grant_entry.id FROM project_types kind
	CROSS JOIN LATERAL jsonb_array_elements_text(COALESCE(kind.action_policy#>'{update,groupIds}', '[]'::jsonb)) AS grant_entry(id)
	UNION
	SELECT unnest(read_group_ids || write_group_ids) FROM field_defs
	WHERE (tenant_id,project_id)=($1,$2)`, access.actor.TenantID, access.projectID)
	if err != nil {
		return err
	}
	return access.lockRecordVisibilityGroups(ctx, groups)
}

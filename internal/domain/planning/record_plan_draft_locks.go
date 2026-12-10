package planning

import "context"

func (access planAccess) lockPlanDraftPermissionGroups(ctx context.Context) error {
	if access.admin || access.actor.IsApplication() {
		return nil
	}
	qRows, qErr := access.tx.QueryContext(ctx, `WITH project_types AS (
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
	WHERE (tenant_id,project_id)=($1,$2)`, access.tenantID(), access.projectID)
	groups, err := scanRows(qRows, qErr, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return err
	}
	return access.lockRecordVisibilityGroups(ctx, groups)
}

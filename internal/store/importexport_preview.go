package store

import (
	"context"
	"encoding/json"
)

func loadActiveCrossSpaceRelationPeers(ctx context.Context, access recordAccess, relationIDs []string) (map[string]string, error) {
	if len(relationIDs) == 0 {
		return map[string]string{}, nil
	}
	type pair struct {
		relationID    string
		peerProjectID string
	}
	items, err := queryRows(ctx, access.tx, func(row scanner) (pair, error) {
		var p pair
		err := row.Scan(&p.relationID, &p.peerProjectID)
		return p, err
	}, `SELECT id, CASE WHEN source_project_id = $2 THEN target_project_id ELSE source_project_id END
		FROM cross_space_relations
		WHERE tenant_id = $1 AND state = 'active' AND id = ANY($3::text[])
			AND (source_project_id = $2 OR target_project_id = $2)`,
		access.actor.TenantID, access.projectID, relationIDs)
	if err != nil {
		return nil, err
	}
	result := make(map[string]string, len(items))
	for _, item := range items {
		result[item.relationID] = item.peerProjectID
	}
	return result, nil
}

func checkProspectiveImportRecordAudience(ctx context.Context, access recordAccess, record Record) error {
	if access.admin {
		return nil
	}
	attributes, err := json.Marshal(record.Values)
	if err != nil {
		return err
	}
	var allowed bool
	err = access.tx.QueryRowContext(ctx, `SELECT project_record_audience_allows(tenant_id, project_id,
		NULL::uuid, NULLIF($4, ''), $5::jsonb, visibility_rules, NULLIF($4, ''))
		FROM entity_types WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
		access.actor.TenantID, access.projectID, record.TypeID, access.memberID(), string(attributes)).Scan(&allowed)
	if err == nil && !allowed {
		return recordAudienceForbidden()
	}
	return err
}

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"

	"ones.local/backend/internal/authzsql"
)

// ReadNotificationChannelFormulasTx projects only formulas with a project-public proof.
func ReadNotificationChannelFormulasTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, typeID string,
	requested []string,
) (map[string]json.RawMessage, error) {
	fields, proofs, err := loadPublicFormulaFieldProofs(ctx, tx, tenantID, projectID, typeID, requested)
	if err != nil {
		return nil, err
	}
	readable := make(map[string]bool)
	eligible := make([]string, 0, len(proofs))
	for id, proof := range proofs {
		if !proof.rollups {
			continue
		}
		eligible = append(eligible, id)
		for field := range proof.fields {
			if field.TypeID == typeID {
				readable[field.FieldID] = true
			}
		}
	}
	if len(eligible) == 0 {
		return nil, nil
	}
	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT jsonb_object_agg(field.key, field.value)
		FROM jsonb_each(r.attributes) field WHERE field.key=ANY($5::text[])), '{}'::jsonb)
		FROM records r WHERE (r.tenant_id,r.project_id,r.id,r.type_id)=($1,$2,$3,$4)
		AND `+authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.Active), tenantID, projectID, recordID, typeID,
		slices.Collect(maps.Keys(readable))).Scan(&raw)
	if err != nil {
		return nil, err
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, err
	}
	access := newRecordAccess(tx, Principal{TenantID: tenantID}, projectID)
	access.publicMetricRead = true
	row := recordFormulaProjectionRow{id: recordID, typeID: typeID, values: values, readable: readable}
	if err := access.projectFormulaRows(ctx, []recordFormulaProjectionRow{row}, map[string][]Field{typeID: fields}, &eligible, false); err != nil {
		return nil, err
	}
	return values, nil
}

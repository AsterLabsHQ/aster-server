package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	formulaexpr "github.com/AsterLabsHQ/aster-server/internal/biz/formula"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

type notificationProjectFields struct {
	admin     bool
	byType    map[string][]fieldDef
	records   map[string]*formulaProjectionRow
	requested map[string]bool
}

// ReadNotificationChannelFormulasTx computes public rollup formulas for the
// channel delivery snapshot. Scalar formulas are computed by the renderer.
func ReadNotificationChannelFormulasTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, typeID string, requested []string) (map[string]json.RawMessage, error) {
	specs, proofs, definitions, err := authzread.ProvePublicFormulaFields(ctx, tx, tenantID, projectID, typeID, requested)
	if err != nil {
		return nil, err
	}
	readable := make(map[string]bool)
	refs := make(map[formulaexpr.RollupRef]bool)
	var eligible []string
	for id, proof := range proofs {
		if len(proof.Rollups) != 0 {
			eligible = append(eligible, id)
			maps.Copy(readable, proof.Fields)
			maps.Copy(refs, proof.Rollups)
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
		slices.Sorted(maps.Keys(readable))).Scan(&raw)
	if err != nil {
		return nil, err
	}
	var attributes map[string]json.RawMessage
	if err := json.Unmarshal(raw, &attributes); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
		return nil, err
	}
	computed := make(map[formulaexpr.RollupRef]formulaexpr.Value, len(refs))
	for id, definition := range definitions {
		values, err := authzread.CalculateRecordRollups(ctx, tx, authzread.RollupScope{TenantID: tenantID, ProjectID: projectID, Public: true}, []string{recordID}, definition, true)
		if err != nil {
			return nil, err
		}
		if len(values) == 0 || values[0].Overflow || values[0].Withheld {
			continue
		}
		for ref := range refs {
			if ref.ID == id {
				if value, available := formulaexpr.DecodeProjectedRollupJSON(definition.Operation, ref, values[0].Value); available {
					computed[ref] = value
				}
			}
		}
	}
	result := formulaexpr.EvaluateFieldsWithRollups(specs, attributes, func(id string) bool { return readable[id] }, computed)
	maps.DeleteFunc(result, func(id string, _ json.RawMessage) bool { return !slices.Contains(eligible, id) })
	return result, nil
}

// ProjectNotificationFieldsTx applies the same formula and rollup visibility
// as work-item query responses on the inbox transaction's snapshot.
func ProjectNotificationFieldsTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, entries []notificationmodel.FieldProjection, requested map[string]map[string]bool) (map[string]map[string]map[string]string, error) {
	projects := make(map[string]*notificationProjectFields, len(requested))
	for projectID, fields := range requested {
		projects[projectID] = &notificationProjectFields{
			byType: make(map[string][]fieldDef), records: make(map[string]*formulaProjectionRow), requested: fields,
		}
	}
	for _, entry := range entries {
		project := projects[entry.ProjectID]
		if project == nil {
			continue
		}
		project.admin = entry.Admin
		record := project.records[entry.RecordID]
		if record == nil {
			record = &formulaProjectionRow{id: entry.RecordID, typeID: entry.TypeID, values: make(map[string]json.RawMessage), readable: make(map[string]bool)}
			project.records[record.id] = record
		}
		if typeFields := project.byType[record.typeID]; !slices.ContainsFunc(typeFields, func(field fieldDef) bool { return field.ID == entry.FieldID }) {
			field := fieldDef{ID: entry.FieldID, Kind: entry.Kind}
			if len(entry.Formula) > 0 {
				if err := json.Unmarshal(entry.Formula, &field.Formula); err != nil {
					return nil, err
				}
			}
			project.byType[record.typeID] = append(typeFields, field)
		}
		if entry.Readable {
			record.readable[entry.FieldID] = true
			record.values[entry.FieldID] = entry.Value
		}
	}
	result := make(map[string]map[string]map[string]string, len(projects))
	for projectID, project := range projects {
		access := newReadAccess(tx, workitemquery.Caller{Subject: subject}, projectID)
		access.admin = project.admin
		fields, err := project.render(ctx, access)
		if err != nil {
			return nil, err
		}
		result[projectID] = fields
	}
	return result, nil
}

func (project notificationProjectFields) render(ctx context.Context, access readAccess) (map[string]map[string]string, error) {
	requested := slices.Sorted(maps.Keys(project.requested))
	rows := make([]formulaProjectionRow, 0, len(project.records))
	for _, record := range project.records {
		rows = append(rows, *record)
	}
	formulaFields, rollups, err := access.prepareFormulaRows(ctx, rows, project.byType, &requested)
	if err != nil {
		return nil, err
	}
	result := make(map[string]map[string]string, len(rows))
	for _, row := range rows {
		fields := make(map[string]string, len(requested))
		for id, raw := range row.values {
			if project.requested[id] {
				fields[id] = notificationmodel.FieldText(raw)
			}
		}
		for _, field := range formulaFields[row.typeID] {
			if field.Formula != nil {
				delete(fields, field.ID)
			}
		}
		for id, value := range evaluateFormulaFieldValues(formulaFields[row.typeID], row.values, row.canRead, rollups[row.id]) {
			if project.requested[id] {
				fields[id] = notificationmodel.FieldText(encodeFormulaValue(value, false))
			}
		}
		result[row.id] = fields
	}
	return result, nil
}

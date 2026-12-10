package store

import (
	"context"
	"encoding/json"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/definitionkit/configengine"
	"ones.local/backend/internal/viewskit"
)

type RecordQueryFilter = viewskit.RecordQueryFilter

func invalidRecordFilter(message string) error { return invalid("invalid_record_filter", message) }

type recordFormulaQueryPredicateMode = configengine.RecordFormulaQueryPredicateMode

const (
	recordFilterNative    = configengine.RecordFilterNative
	recordFilterCandidate = configengine.RecordFilterCandidate
	recordFilterComputed  = configengine.RecordFilterComputed
)

func buildRecordQueryFilter(ctx context.Context, access recordAccess, filter *RecordQueryFilter, typeIDs []string, query *recordQueryStatement) (string, error) {
	if filter == nil {
		return "", nil
	}
	fields, err := loadRecordFilterFields(ctx, access, typeIDs, configengine.CollectRecordFilterFields(*filter, nil))
	if err != nil {
		return "", err
	}
	return recordQueryFilterPredicate(filter, fields, query, recordFilterNative)
}

func loadRecordFilterFields(ctx context.Context, access recordAccess, typeIDs []string, fieldIDs []string) (map[string]configengine.RecordFilterField, error) {
	if len(typeIDs) != 1 {
		return nil, invalid("record_filter_requires_type", "按字段筛选时必须选择一个工作项类型")
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT f.id, f.kind, COALESCE(f.formula->>'resultKind',''), COALESCE((
		SELECT jsonb_agg(o.id) FROM field_options o WHERE (o.tenant_id, o.project_id, o.type_id, o.field_id)
			= (f.tenant_id, f.project_id, f.type_id, f.id)), '[]'::jsonb)
		FROM field_defs f JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (f.tenant_id, f.project_id, f.type_id)
		WHERE (f.tenant_id, f.project_id, f.type_id) = ($1, $2, $3) AND f.id = ANY($4::text[])
		AND ($6::boolean OR cardinality(kind.read_group_ids) = 0 OR `+
		authzsql.ActivePermissionGroup(authzsql.Ref("kind.tenant_id"), authzsql.Ref("kind.project_id"), authzsql.Param(5), authzsql.GroupIDsColumn(authzsql.Table("kind")))+`)`,
		access.actor.TenantID, access.projectID, typeIDs[0], fieldIDs, access.memberID(), access.admin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	fields := make(map[string]configengine.RecordFilterField, len(fieldIDs))
	for rows.Next() {
		var id, resultKind string
		var field configengine.RecordFilterField
		var options []byte
		if err := rows.Scan(&id, &field.Kind, &resultKind, &options); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(options, &field.Options); err != nil {
			return nil, err
		}
		if field.Kind == formulaFieldKind {
			field.Formula = true
			if isFormulaResultKind(resultKind) {
				field.Kind = resultKind
			}
		}
		fields[id] = field
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return fields, nil
}

func recordQueryFilterPredicate(filter *RecordQueryFilter, fields map[string]configengine.RecordFilterField, query *recordQueryStatement,
	mode recordFormulaQueryPredicateMode,
) (string, error) {
	if filter == nil {
		return "", nil
	}
	return configengine.RecordFilterPredicateInMode(*filter, fields, query.bind, query.fieldReadableSQL("filter_field"), mode)
}

func recordFilterPredicate(filter RecordQueryFilter, fields map[string]configengine.RecordFilterField, bind func(any) string) (string, error) {
	return recordFilterPredicateWithReadAccess(filter, fields, bind, authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4)))
}

func recordFilterPredicateWithReadAccess(filter RecordQueryFilter, fields map[string]configengine.RecordFilterField, bind func(any) string, readableSQL string) (string, error) {
	return configengine.RecordFilterPredicateInMode(filter, fields, bind, readableSQL, recordFilterNative)
}

package store

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"ones.local/backend/internal/authzsql"
)

func invalidRelatedViewAnchorOperand() error {
	return invalidRecordFilter("当前工作项字段仅可用于同类型标量字段的相等比较，并且不能同时指定固定值")
}

func supportsRelatedViewAnchorKind(kind string) bool {
	switch kind {
	case "text", "number", "percentage", "boolean", "date", "url":
		return true
	default:
		return false
	}
}

func validRelatedViewAnchorOperand(id, operator string, value json.RawMessage) bool {
	return configIdentifier.MatchString(id) && operator == "eq" && value == nil
}

func visitRelatedViewLocalAnchorOperands(filter *RecordQueryFilter, visit func(*RecordQueryFilter)) {
	if filter == nil {
		return
	}
	if filter.AnchorFieldID != "" {
		visit(filter)
	}
	for i := range filter.All {
		visitRelatedViewLocalAnchorOperands(&filter.All[i], visit)
	}
	for i := range filter.Any {
		visitRelatedViewLocalAnchorOperands(&filter.Any[i], visit)
	}
}

func visitRelatedViewCrossAnchorOperands(filter *CrossSpaceRelatedViewFilter, visit func(*CrossSpaceRelatedViewFilter)) {
	if filter == nil {
		return
	}
	if filter.AnchorFieldID != "" {
		visit(filter)
	}
	for i := range filter.All {
		visitRelatedViewCrossAnchorOperands(&filter.All[i], visit)
	}
	for i := range filter.Any {
		visitRelatedViewCrossAnchorOperands(&filter.Any[i], visit)
	}
}

func relatedViewAnchorOperandIDs(sources []ProjectDetailRelatedViewSource) []string {
	ids := make(map[string]bool)
	for _, source := range sources {
		visitRelatedViewLocalAnchorOperands(source.Filter, func(filter *RecordQueryFilter) { ids[filter.AnchorFieldID] = true })
		visitRelatedViewCrossAnchorOperands(source.CrossSpaceFilter, func(filter *CrossSpaceRelatedViewFilter) { ids[filter.AnchorFieldID] = true })
	}
	return slices.Sorted(maps.Keys(ids))
}

func validateRelatedViewAnchorOperands(source ProjectDetailRelatedViewSource, anchorFields map[string]bool, fields map[string]ProjectField) error {
	valid := func(id, kind string) bool {
		return anchorFields[id] && supportsRelatedViewAnchorKind(kind) && fields[id].Kind == kind
	}
	var invalid bool
	visitRelatedViewLocalAnchorOperands(source.Filter, func(filter *RecordQueryFilter) {
		invalid = invalid || !valid(filter.AnchorFieldID, fields[filter.FieldID].Kind)
	})
	visitRelatedViewCrossAnchorOperands(source.CrossSpaceFilter, func(filter *CrossSpaceRelatedViewFilter) {
		invalid = invalid || !valid(filter.AnchorFieldID, filter.FieldKind)
	})
	if invalid {
		return invalidRelatedViewAnchorOperand()
	}
	return nil
}

func resolveRelatedViewAnchorOperands(ctx context.Context, access recordAccess, record Record, anchorRevision WorkItemRevision,
	view ProjectDetailRelatedView,
) (ProjectDetailRelatedView, string, error) {
	ids := relatedViewAnchorOperandIDs(view.Sources)
	if len(ids) == 0 {
		return view, "", nil
	}
	// Writes hold the project lock. Also lock tenant group grants before using
	// any protected value as a condition in the transaction.
	if access.writing && !access.admin && !access.actor.IsApplication() {
		groups, err := queryRows(ctx, access.tx, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		}, `SELECT DISTINCT unnest(read_group_ids) FROM field_defs
			WHERE (tenant_id,project_id,type_id) = ($1,$2,$3) AND id = ANY($4::text[])`,
			access.actor.TenantID, access.projectID, record.TypeID, ids)
		if err != nil {
			return ProjectDetailRelatedView{}, "", err
		}
		if err := access.lockRecordVisibilityGroups(ctx, groups); err != nil {
			return ProjectDetailRelatedView{}, "", err
		}
	}
	visible, err := readRelatedViewAnchorFieldValues(ctx, access, record.ID, ids)
	if err != nil {
		return ProjectDetailRelatedView{}, "", err
	}
	values := make(map[string]json.RawMessage, len(visible))
	for _, item := range visible {
		if len(item.value) == 0 || recordValueCleared(item.value) || !supportsRelatedViewAnchorKind(item.kind) {
			continue
		}
		if _, _, err := recordFilterOperand(RecordQueryFilter{Operator: "eq", Value: item.value}, recordFilterField{kind: item.kind}); err != nil {
			continue
		}
		if normalized, err := normalizeRecordFilterValue(item.value); err == nil {
			values[item.id] = normalized
		}
	}
	view.Sources = slices.Clone(view.Sources)
	for i := range view.Sources {
		source := &view.Sources[i]
		source.Filter = cloneRecordFilter(source.Filter, nil)
		visitRelatedViewLocalAnchorOperands(source.Filter, func(filter *RecordQueryFilter) {
			if value := values[filter.AnchorFieldID]; value != nil {
				filter.AnchorFieldID, filter.Value = "", value
			}
		})
		source.CrossSpaceFilter = cloneCrossSpaceRelatedViewFilter(source.CrossSpaceFilter)
		visitRelatedViewCrossAnchorOperands(source.CrossSpaceFilter, func(filter *CrossSpaceRelatedViewFilter) {
			if value := values[filter.AnchorFieldID]; value != nil {
				filter.AnchorFieldID, filter.Value = "", value
			}
		})
	}
	// Only availability and caller-scoped revision enter cursor/guard state; field data never does.
	var stamp strings.Builder
	stamp.WriteString(string(anchorRevision))
	stamp.WriteByte(0)
	for _, id := range ids {
		if values[id] != nil {
			stamp.WriteByte('1')
		} else {
			stamp.WriteByte('0')
		}
	}
	return view, recordQueryChecksum([]byte(stamp.String())), nil
}

type relatedViewAnchorFieldValue struct {
	id, kind string
	value    []byte
}

func readRelatedViewAnchorFieldValues(ctx context.Context, access recordAccess, recordID string,
	ids []string) ([]relatedViewAnchorFieldValue, error) {
	return queryRows(ctx, access.tx, func(row scanner) (relatedViewAnchorFieldValue, error) {
		var item relatedViewAnchorFieldValue
		err := row.Scan(&item.id, &item.kind, &item.value)
		return item, err
	}, `SELECT field.id, field.kind, r.attributes->field.id FROM records r
		JOIN field_defs field ON (field.tenant_id,field.project_id,field.type_id) = (r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id,r.id) = ($1,$2,$3::uuid)
		  AND field.id = ANY($6::text[]) AND `+authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(4), authzsql.Param(5)),
		access.actor.TenantID, access.projectID, recordID, access.memberID(), access.admin, ids)
}

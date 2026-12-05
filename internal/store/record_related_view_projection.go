package store

import (
	"context"
	"encoding/json"
	"slices"

	"ones.local/backend/internal/authzsql"
)

func projectDetailRelatedRows(ctx context.Context, anchor crossSpaceLinkReadAnchor, definitions []ProjectRelatedViewColumn,
	rows []detailRelatedRow) ([]RecordRelatedViewItem, []RecordRelatedViewColumn, error) {
	items, err := projectDetailRelatedSummaries(ctx, anchor, rows)
	if err != nil {
		return nil, nil, err
	}
	readable, err := projectDetailRelatedCells(ctx, anchor.access, definitions, items)
	if err != nil {
		return nil, nil, err
	}
	columns := make([]RecordRelatedViewColumn, 0, len(definitions))
	for position, column := range definitions {
		if column.Kind == "field" && !readable[column.ID] {
			continue
		}
		columns = append(columns, relatedViewColumnDescriptor(column, position))
	}
	return items, columns, nil
}

func relatedViewColumnDescriptor(column ProjectRelatedViewColumn, position int) RecordRelatedViewColumn {
	if column.Kind == "field" {
		return RecordRelatedViewColumn{ID: column.ID, Kind: column.Kind, Name: column.Name, Position: position, FieldKind: column.FieldKind}
	}
	name := map[string]string{"title": "工作项名称", "status": "状态", "type": "工作项类型", "project": "所属项目"}[column.Kind]
	return RecordRelatedViewColumn{ID: column.Kind, Kind: column.Kind, Name: name, Position: position}
}

func configuredRelatedViewColumns(definitions []ProjectRelatedViewColumn) []RecordRelatedViewColumn {
	columns := make([]RecordRelatedViewColumn, len(definitions))
	for i, column := range definitions {
		columns[i] = relatedViewColumnDescriptor(column, i)
	}
	return columns
}

func projectDetailRelatedSummaries(ctx context.Context, anchor crossSpaceLinkReadAnchor, rows []detailRelatedRow) ([]RecordRelatedViewItem, error) {
	items := make([]RecordRelatedViewItem, len(rows))
	if len(rows) == 0 {
		return items, nil
	}
	projects, identity, member := crossSpaceAccessibleProjects(anchor.access.actor)
	projectIDs := make([]string, 0, len(rows))
	recordIDs := make([]string, 0, len(rows))
	for _, row := range rows {
		projectIDs = append(projectIDs, row.ProjectID)
		recordIDs = append(recordIDs, row.RecordID)
	}
	result, err := anchor.access.tx.QueryContext(ctx, `WITH `+projects+` SELECT selected.ordinality, r.project_id, project.name,
		r.id,r.type_id,kind.name,r.title,r.status,`+recordLinkStatusLabelSQL+`,project.admin
		FROM unnest($3::text[],$4::uuid[]) WITH ORDINALITY AS selected(project_id,record_id,ordinality)
		JOIN accessible_projects project ON project.id = selected.project_id
		JOIN records r ON (r.tenant_id,r.project_id,r.id) = ($1,selected.project_id,selected.record_id)
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id) = (r.tenant_id,r.project_id,r.type_id)
		JOIN project_config_revisions config ON (config.tenant_id,config.project_id,config.revision) = (r.tenant_id,r.project_id,r.config_revision)
		LEFT JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key) =
			(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		WHERE r.archived_at IS NULL AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref(member), authzsql.Ref("project.admin"), authzsql.NotDeleted), anchor.access.actor.TenantID, identity, projectIDs, recordIDs)
	if err != nil {
		return nil, err
	}
	defer result.Close()
	targets := make([]workItemRevisionTarget, 0, len(rows))
	for result.Next() {
		var position int
		var item RecordRelatedViewItem
		var admin bool
		if err := result.Scan(&position, &item.ProjectID, &item.ProjectName, &item.RecordID, &item.TypeID, &item.TypeName,
			&item.Title, &item.Status, &item.StatusLabel, &admin); err != nil {
			return nil, err
		}
		item.SourceIDs = rows[position-1].sourceIDs
		item.GroupKey, item.GroupLabel = rows[position-1].groupKey, rows[position-1].groupLabel
		item.Values = make(map[string]json.RawMessage)
		items[position-1] = item
		targets = append(targets, workItemRevisionTarget{
			workItemRevisionKey: workItemRevisionKey{projectID: item.ProjectID, recordID: item.RecordID},
			admin:               admin,
		})
	}
	if err := result.Err(); err != nil {
		return nil, err
	}
	revisions, err := loadWorkItemRevisionScope(ctx, anchor.access.tx, anchor.access.actor, targets, authzsql.Active)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].Revision = revisions[workItemRevisionKey{projectID: items[i].ProjectID, recordID: items[i].RecordID}]
	}
	return slices.DeleteFunc(items, func(item RecordRelatedViewItem) bool { return item.Revision == "" }), nil
}

type detailRelatedCells struct {
	positions  []int
	projectIDs []string
	recordIDs  []string
	columnIDs  []string
	fieldIDs   []string
	fieldKeys  []string
	fieldKinds []string
}

func collectDetailRelatedCells(columns []ProjectRelatedViewColumn, items []RecordRelatedViewItem) detailRelatedCells {
	var selected detailRelatedCells
	for position, item := range items {
		// When a row matches multiple sources, the first readable mapping in view
		// source order supplies its cell. A mapped readable empty value stays empty.
		for _, sourceID := range item.SourceIDs {
			for _, column := range columns {
				for _, mapping := range column.Mappings {
					if mapping.SourceID != sourceID {
						continue
					}
					selected.positions = append(selected.positions, position)
					selected.projectIDs = append(selected.projectIDs, item.ProjectID)
					selected.recordIDs = append(selected.recordIDs, item.RecordID)
					selected.columnIDs = append(selected.columnIDs, column.ID)
					selected.fieldIDs = append(selected.fieldIDs, mapping.FieldID)
					selected.fieldKeys = append(selected.fieldKeys, mapping.FieldKey)
					selected.fieldKinds = append(selected.fieldKinds, column.FieldKind)
				}
			}
		}
	}
	return selected
}

func projectDetailRelatedCells(ctx context.Context, access recordAccess, columns []ProjectRelatedViewColumn,
	items []RecordRelatedViewItem) (map[string]bool, error) {
	selected := collectDetailRelatedCells(columns, items)
	readable := make(map[string]bool)
	if len(selected.positions) == 0 {
		return readable, nil
	}
	projects, identity, member := crossSpaceAccessibleProjects(access.actor)
	rows, err := access.tx.QueryContext(ctx, `WITH `+projects+` SELECT wanted.item, wanted.column_id, field.kind, r.attributes->field.id,
		CASE WHEN field.kind IN ('select','multi_select') THEN COALESCE((SELECT jsonb_agg(jsonb_build_object('id',opt.id,'label',opt.label))
			FROM field_options opt WHERE (opt.tenant_id,opt.project_id,opt.type_id,opt.field_id) =
			(field.tenant_id,field.project_id,field.type_id,field.id)), '[]'::jsonb) ELSE '[]'::jsonb END
		FROM unnest($3::integer[],$4::text[],$5::uuid[],$6::text[],$7::text[],$8::text[],$9::text[]) WITH ORDINALITY AS
			wanted(item,project_id,record_id,column_id,field_id,field_key,field_kind,ordinality)
		JOIN accessible_projects project ON project.id = wanted.project_id
		JOIN records r ON (r.tenant_id,r.project_id,r.id) = ($1,wanted.project_id,wanted.record_id)
		JOIN field_defs field ON (field.tenant_id,field.project_id,field.type_id) = (r.tenant_id,r.project_id,r.type_id)
			AND field.kind = wanted.field_kind
			AND ((wanted.field_id <> '' AND field.id = wanted.field_id) OR (wanted.field_key <> '' AND field.key = wanted.field_key))
		WHERE `+authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Ref(member), authzsql.Ref("project.admin"))+` ORDER BY wanted.ordinality`, access.actor.TenantID,
		identity, selected.positions, selected.projectIDs, selected.recordIDs, selected.columnIDs, selected.fieldIDs, selected.fieldKeys, selected.fieldKinds)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type cellKey struct {
		item   int
		column string
	}
	seen := make(map[cellKey]bool)
	for rows.Next() {
		var itemIndex int
		var columnID, kind string
		var payload, rawOptions []byte
		if err := rows.Scan(&itemIndex, &columnID, &kind, &payload, &rawOptions); err != nil {
			return nil, err
		}
		key := cellKey{itemIndex, columnID}
		if seen[key] {
			continue
		}
		seen[key], readable[columnID] = true, true
		if len(payload) == 0 {
			continue
		}
		item := &items[itemIndex]
		item.Values[columnID] = json.RawMessage(payload)
		field := Field{Kind: kind}
		if kind == "select" || kind == "multi_select" {
			if err := json.Unmarshal(rawOptions, &field.Options); err != nil {
				return nil, err
			}
		}
		if label, ok := panoramaDisplayValue(field, payload); ok {
			if item.DisplayValues == nil {
				item.DisplayValues = make(map[string]string)
			}
			item.DisplayValues[columnID] = label
		}
	}
	return readable, rows.Err()
}

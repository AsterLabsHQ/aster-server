package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
)

type configScope struct {
	tx      *sql.Tx
	tenant  string
	project string
}

func (scope configScope) checkCompatibility(ctx context.Context, previous, next ProjectConfig) error {
	kinds := indexBy(next.Types, func(kind Type) string { return kind.ID })
	keys := indexBy(next.Types, func(kind Type) string { return kind.Key })
	var nodeTrackingDisabled []string
	for _, old := range previous.Types {
		current, stays := kinds[old.ID]
		if replacement, exists := keys[old.Key]; exists && replacement.ID != old.ID {
			return conflict("type_key_reused", "已有类型键不可在同一次发布中分配给新的类型标识")
		}
		if stays && old.Key != current.Key {
			return conflict("immutable_type_key", "已发布类型的键保持固定，可修改类型名称")
		}
		if !stays || old.IsTask != current.IsTask {
			if err := scope.requireNoMatch(ctx, "type_in_use", "已有记录的类型不可删除或切换子任务能力",
				`SELECT EXISTS (SELECT 1 FROM records WHERE tenant_id = $1 AND project_id = $2 AND type_id = $3)`, old.ID); err != nil {
				return err
			}
		}
		if stays {
			if err := scope.checkFields(ctx, old, current, next.managedDefinitions()); err != nil {
				return err
			}
			if workTimeTrackingAllowsNode(old.WorkTimeTracking) && !workTimeTrackingAllowsNode(current.WorkTimeTracking) {
				nodeTrackingDisabled = append(nodeTrackingDisabled, current.ID)
			}
		}
	}
	if err := scope.checkPinnedNodeWorkTimeTracking(ctx, nodeTrackingDisabled); err != nil {
		return err
	}
	relations := indexBy(next.Relations, func(relation Relation) string { return relation.ID })
	for _, old := range previous.Relations {
		current, stays := relations[old.ID]
		if !stays || old.SourceTypeID != current.SourceTypeID || old.TargetTypeID != current.TargetTypeID {
			if err := scope.requireNoMatch(ctx, "relation_in_use", "已有记录关联的关系不可删除或更换两端类型",
				`SELECT EXISTS (SELECT 1 FROM record_links WHERE tenant_id = $1 AND project_id = $2 AND relation_id = $3)`, old.ID); err != nil {
				return err
			}
		}
		if stays {
			if err := scope.checkRelation(ctx, old, current); err != nil {
				return err
			}
		}
	}
	return nil
}

func (scope configScope) checkFields(ctx context.Context, previous, next Type, spaceManaged bool) error {
	fields := indexBy(next.Fields, func(field Field) string { return field.ID })
	keys := indexBy(next.Fields, func(field Field) string { return field.Key })
	oldFields := indexBy(previous.Fields, func(field Field) string { return field.ID })
	for _, old := range previous.Fields {
		current, stays := fields[old.ID]
		if replacement, exists := keys[old.Key]; exists && replacement.ID != old.ID {
			return conflict("field_key_reused", "已有字段键不可在同一次发布中分配给新的字段标识")
		}
		if stays && old.Key != current.Key {
			return conflict("immutable_field_key", "已发布字段的键保持固定，可修改字段名称")
		}
		if !stays || old.Kind != current.Kind {
			if old.Kind == attachmentFieldKind {
				if err := scope.checkPinnedAttachmentForms(ctx, previous.ID, old.ID, ""); err != nil {
					return err
				}
			}
			usesField := `SELECT EXISTS (SELECT 1 FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2
				AND r.type_id = $3 AND r.attributes ? $4`
			if !stays && spaceManaged {
				usesField += ` AND EXISTS (SELECT 1 FROM project_config_revisions c
					WHERE (c.tenant_id, c.project_id, c.revision) = (r.tenant_id, r.project_id, r.config_revision)
					  AND c.space_release_revision IS NULL AND c.definition_template_id IS NULL AND c.definition_project_revision IS NULL)`
			}
			if err := scope.requireNoMatch(ctx, "field_in_use", "已填写的字段不可删除或更换数据类型",
				usesField+`)`, previous.ID, old.ID); err != nil {
				return err
			}
			continue
		}
		if current.Kind == compoundFieldKind {
			if err := scope.checkCompoundField(ctx, previous.ID, old, current); err != nil {
				return err
			}
			continue
		}
		options := indexBy(current.Options, func(option Option) string { return option.ID })
		removed := make([]string, 0)
		for _, option := range old.Options {
			if _, exists := options[option.ID]; !exists {
				removed = append(removed, option.ID)
			}
		}
		if len(removed) > 0 {
			matches := `attributes->>$4 = ANY($5::text[])`
			if current.Kind == "multi_select" {
				matches = `(attributes->$4) ?| $5::text[]`
			}
			if err := scope.requireNoMatch(ctx, "option_in_use", "已被记录选用的字段选项不可删除",
				`SELECT EXISTS (SELECT 1 FROM records WHERE tenant_id = $1 AND project_id = $2
				AND type_id = $3 AND `+matches+`)`, previous.ID, old.ID, removed); err != nil {
				return err
			}
		}
	}
	for _, field := range next.Fields {
		if field.hasReadRestrictions() && !oldFields[field.ID].hasReadRestrictions() {
			if err := scope.checkPinnedNodeConditionField(ctx, next.ID, field.ID); err != nil {
				return err
			}
		}
		if spaceManaged && oldFields[field.ID].ID == "" {
			if err := scope.checkHistoricalField(ctx, next.ID, field); err != nil {
				return err
			}
		}
		if !field.Required || oldFields[field.ID].Required {
			continue
		}
		constraint := ""
		switch field.Kind {
		case "text", "number", "boolean", "select":
			if !spaceManaged {
				// Preserve the historical legacy exemption for these four kinds.
				constraint = " AND archived_at IS NULL"
			}
		}
		valid, err := scope.storedFieldValuesMatch(ctx, next.ID, field, constraint)
		if err != nil {
			return err
		}
		if !valid {
			return conflict("required_field_has_missing_values", "存在未有效填写此字段的工作项，请先补齐再设为必填")
		}
	}
	return nil
}

func (scope configScope) checkCompoundField(ctx context.Context, typeID string, previous, current Field) error {
	if !compoundFieldConstraintsChanged(previous, current) {
		return nil
	}
	previousChildren := indexBy(previous.Children, func(child CompoundFieldChild) string { return child.ID })
	changedKinds := make(map[string]bool)
	for _, child := range current.Children {
		if old, found := previousChildren[child.ID]; found && old.Kind != child.Kind {
			changedKinds[child.ID] = true
		}
	}
	valid, err := scope.storedFieldValuesMatchWith(ctx, typeID, current.ID, " AND attributes ? $4", func(raw json.RawMessage) bool {
		if validateSnapshotFieldValue(current, raw) != nil {
			return false
		}
		if len(changedKinds) != 0 {
			var rows []map[string]json.RawMessage
			if json.Unmarshal(raw, &rows) != nil {
				return false
			}
			for _, row := range rows {
				for id := range row {
					if changedKinds[id] {
						return false
					}
				}
			}
		}
		return true
	})
	if err != nil {
		return err
	}
	if !valid {
		return conflict("compound_field_in_use", "已有复合字段值与子字段类型、选项或必填规则冲突，请先补齐或调整数据")
	}
	return nil
}

func compoundFieldConstraintsChanged(previous, current Field) bool {
	before := indexBy(previous.Children, func(child CompoundFieldChild) string { return child.ID })
	after := indexBy(current.Children, func(child CompoundFieldChild) string { return child.ID })
	for _, child := range previous.Children {
		next, found := after[child.ID]
		if !found || next.Kind != child.Kind {
			return true
		}
		for _, option := range child.Options {
			if !slices.ContainsFunc(next.Options, func(candidate Option) bool { return candidate.ID == option.ID }) {
				return true
			}
		}
	}
	for _, child := range current.Children {
		if child.Required && !before[child.ID].Required {
			return true
		}
	}
	return false
}

func (scope configScope) checkPinnedNodeConditionField(ctx context.Context, typeID, fieldID string) error {
	return scope.requireNoMatch(ctx, "restricted_pinned_node_condition_field", "已有工作项的固定节点流使用此字段作为分支或默认负责人条件，无法新增读取限制",
		`SELECT EXISTS (SELECT 1 FROM project_record_flows flow
			WHERE flow.tenant_id = $1 AND flow.project_id = $2 AND flow.type_id = $3
			AND EXISTS (SELECT 1 FROM records r WHERE (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
				= (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key))
			AND (jsonb_path_exists(flow.snapshot, '$.nodeFlow.edges[*].condition ? (@.fieldId == $field)', jsonb_build_object('field', $4::text))
				OR jsonb_path_exists(flow.snapshot, '$.nodeFlow.nodes[*].assigneeDefaults.rules[*].conditions[*] ? (@.fieldId == $field)',
					jsonb_build_object('field', $4::text))))`, typeID, fieldID)
}

func (scope configScope) checkHistoricalField(ctx context.Context, typeID string, field Field) error {
	const code, message = "historical_field_incompatible", "重新绑定的字段须兼容旧实例中的字段键、数据类型、选项和子字段"
	childKinds := make(map[string]string, len(field.Children))
	for _, child := range field.Children {
		childKinds[child.ID] = child.Kind
	}
	kinds, err := json.Marshal(childKinds)
	if err != nil {
		return err
	}
	if err := scope.requireNoMatch(ctx, code, message,
		`SELECT EXISTS (SELECT 1 FROM records r
			WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.type_id = $3 AND r.attributes ? $4
			  AND EXISTS (SELECT 1 FROM project_config_revisions c
			           CROSS JOIN LATERAL jsonb_array_elements(c.snapshot->'types') kind
			           CROSS JOIN LATERAL jsonb_array_elements(kind.value->'fields') old
			           WHERE (c.tenant_id, c.project_id) = (r.tenant_id, r.project_id) AND c.revision >= r.config_revision
			             AND kind.value->>'id' = r.type_id AND old->>'id' = $4
			             AND (old->>'key' IS DISTINCT FROM $5 OR old->>'kind' IS DISTINCT FROM $6 OR EXISTS (
			                 SELECT 1 FROM jsonb_array_elements(COALESCE(old->'children', '[]'::jsonb)) child
			                 WHERE child->>'kind' IS DISTINCT FROM ($7::jsonb)->>(child->>'id')
			                   AND EXISTS (SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.attributes->$4) = 'array'
			                       THEN r.attributes->$4 ELSE '[]'::jsonb END) row_value WHERE row_value ? (child->>'id'))))))`,
		typeID, field.ID, field.Key, field.Kind, string(kinds)); err != nil {
		return err
	}
	// A separate required-field check handles valid but empty historical values.
	field.Required = false
	valid, err := scope.storedFieldValuesMatch(ctx, typeID, field, " AND attributes ? $4")
	if err != nil {
		return err
	}
	if !valid {
		return conflict(code, message)
	}
	return nil
}

func (scope configScope) storedFieldValuesMatch(ctx context.Context, typeID string, field Field, constraint string) (bool, error) {
	return scope.storedFieldValuesMatchWith(ctx, typeID, field.ID, constraint, func(raw json.RawMessage) bool {
		return validateSnapshotFieldValue(field, raw) == nil
	})
}

func (scope configScope) storedFieldValuesMatchWith(ctx context.Context, typeID, fieldID, constraint string, valid func(json.RawMessage) bool) (bool, error) {
	rows, err := scope.tx.QueryContext(ctx, `SELECT attributes->$4 FROM records
		WHERE tenant_id = $1 AND project_id = $2 AND type_id = $3`+constraint,
		scope.tenant, scope.project, typeID, fieldID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return false, err
		}
		if !valid(raw) {
			return false, nil
		}
	}
	return true, rows.Err()
}

func (scope configScope) checkRelation(ctx context.Context, previous, next Relation) error {
	if next.TargetFieldID != "" && (previous.TargetFieldID != next.TargetFieldID || previous.TargetOptionID != next.TargetOptionID) {
		if err := scope.requireNoMatch(ctx, "relation_filter_in_use", "新分类规则与已有关系记录冲突",
			`SELECT EXISTS (SELECT 1 FROM record_links l
			JOIN records target ON (target.tenant_id, target.project_id, target.id) = (l.tenant_id, l.project_id, l.target_id)
			WHERE l.tenant_id = $1 AND l.project_id = $2 AND l.relation_id = $3
			  AND (target.attributes->>$4) IS DISTINCT FROM $5)`, next.ID, next.TargetFieldID, next.TargetOptionID); err != nil {
			return err
		}
	}
	if next.SourceMax != nil && (previous.SourceMax == nil || *previous.SourceMax != *next.SourceMax) {
		if err := scope.requireNoMatch(ctx, "relation_limit_in_use", "来源侧数量限制与已有关系记录冲突",
			`SELECT EXISTS (SELECT 1 FROM record_links WHERE tenant_id = $1 AND project_id = $2 AND relation_id = $3
			GROUP BY source_id HAVING COUNT(*) > $4)`, next.ID, *next.SourceMax); err != nil {
			return err
		}
	}
	if next.TargetMax != nil && (previous.TargetMax == nil || *previous.TargetMax != *next.TargetMax) {
		if err := scope.requireNoMatch(ctx, "relation_limit_in_use", "目标侧数量限制与已有关系记录冲突",
			`SELECT EXISTS (SELECT 1 FROM record_links WHERE tenant_id = $1 AND project_id = $2 AND relation_id = $3
			GROUP BY target_id HAVING COUNT(*) > $4)`, next.ID, *next.TargetMax); err != nil {
			return err
		}
	}
	return nil
}

func (scope configScope) requireNoMatch(ctx context.Context, code, message, statement string, args ...any) error {
	var exists bool
	if err := scope.tx.QueryRowContext(ctx, statement, scope.args(args...)...).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return conflict(code, message)
	}
	return nil
}

func (scope configScope) args(args ...any) []any {
	return append([]any{scope.tenant, scope.project}, args...)
}

package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"

	"ones.local/backend/internal/definitionkit/configengine"
	"ones.local/backend/internal/viewskit"
	"ones.local/backend/internal/workitemkit"
)

func requireNoMatchRow(row *sql.Row, code, message string) error {
	var exists bool
	if err := row.Scan(&exists); err != nil {
		return err
	}
	if exists {
		return conflict(code, message)
	}
	return nil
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
			if err := requireNoMatchRow(scope.tx.QueryRowContext(ctx,
				`SELECT EXISTS (SELECT 1 FROM records WHERE tenant_id = $1 AND project_id = $2 AND type_id = $3)`,
				scope.args(old.ID)...), "type_in_use", "已有记录的类型不可删除或切换子任务能力"); err != nil {
				return err
			}
		}
		if stays {
			if err := scope.checkVersionedMedia(ctx, old, current); err != nil {
				return err
			}
			if err := scope.checkFields(ctx, old, current); err != nil {
				return err
			}
			if configengine.WorkTimeTrackingAllowsNode(old.WorkTimeTracking) && !configengine.WorkTimeTrackingAllowsNode(current.WorkTimeTracking) {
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
			if err := requireNoMatchRow(scope.tx.QueryRowContext(ctx,
				`SELECT EXISTS (SELECT 1 FROM record_links WHERE tenant_id = $1 AND project_id = $2 AND relation_id = $3)`,
				scope.args(old.ID)...), "relation_in_use", "已有记录关联的关系不可删除或更换两端类型"); err != nil {
				return err
			}
		}
		if stays {
			if err := scope.checkRelation(ctx, old, current); err != nil {
				return err
			}
		}
	}
	return scope.checkRecordHierarchyPublication(ctx, previous.Relations, next.Relations)
}

// This check runs in both preview and publication. Archived and recycled
// records retain their version chain and their original workflow snapshot.
func (scope configScope) checkVersionedMedia(ctx context.Context, previous, next Type) error {
	if !next.VersionedMedia {
		if !previous.VersionedMedia {
			return nil
		}
		return requireNoMatchRow(scope.tx.QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM records
			 WHERE tenant_id=$1 AND project_id=$2 AND type_id=$3 AND media_version_no>0)`,
			scope.args(previous.ID)...), "media_versions_in_use", "已有媒体版本的类型不能关闭版本化媒体")
	}
	if !previous.VersionedMedia {
		for _, field := range previous.Fields {
			if field.ID == configengine.MediaFieldID || field.Key == configengine.MediaFieldID || field.Name == configengine.MediaFieldName {
				return conflict("reserved_media_field", "请先移除与媒体版本系统字段冲突的旧字段")
			}
		}
	}
	for _, field := range next.Fields {
		if field.ID != configengine.MediaFieldID {
			continue
		}
		roles := slices.Concat(field.ReadRoleIDs, field.WriteRoleIDs)
		if len(roles) == 0 {
			return nil
		}
		// Availability in the new definition alone is insufficient. A role
		// introduced later cannot be assigned to a record pinned to an old flow.
		return requireNoMatchRow(scope.tx.QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM records r
			 LEFT JOIN project_record_flows pinned
			 ON (pinned.tenant_id,pinned.project_id,pinned.config_revision,pinned.type_id,pinned.flow_key)
			   =(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
			 WHERE r.tenant_id=$1 AND r.project_id=$2 AND r.type_id=$3
			 AND EXISTS (SELECT 1 FROM unnest($4::text[]) expected(id)
			 WHERE NOT EXISTS (SELECT 1 FROM jsonb_array_elements(pinned.snapshot->'roles') item
			 WHERE item->>'id'=expected.id)))`, scope.args(next.ID, roles)...),
			"media_role_unavailable", "已有工作项的流程不支持此媒体权限角色，请先升级流程")
	}
	return conflict("missing_media_field", "版本化媒体缺少系统字段")
}

func (scope configScope) checkFields(ctx context.Context, previous, next Type) error {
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
			if old.Kind == workitemkit.AttachmentFieldKind {
				if err := scope.checkPinnedAttachmentForms(ctx, previous.ID, old.ID, ""); err != nil {
					return err
				}
			}
			if stays {
				if err := requireNoMatchRow(scope.tx.QueryRowContext(ctx,
					`SELECT EXISTS (SELECT 1 FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2
					AND r.type_id = $3 AND r.attributes ? $4)`,
					scope.args(previous.ID, old.ID)...), "field_in_use", "已填写的字段不可更换数据类型"); err != nil {
					return err
				}
			}
			continue
		}
		if current.Kind == workitemkit.CompoundFieldKind {
			if err := scope.checkCompoundField(ctx, previous.ID, old, current); err != nil {
				return err
			}
			continue
		}
		options := indexBy(current.Options, func(option configengine.Option) string { return option.ID })
		removed := make([]string, 0)
		for _, option := range old.Options {
			if _, exists := options[option.ID]; !exists {
				removed = append(removed, option.ID)
			}
		}
		if len(removed) > 0 {
			var row *sql.Row
			if current.Kind == "multi_select" {
				row = scope.tx.QueryRowContext(ctx,
					`SELECT EXISTS (SELECT 1 FROM records WHERE tenant_id = $1 AND project_id = $2
					AND type_id = $3 AND (attributes->$4) ?| $5::text[])`,
					scope.args(previous.ID, old.ID, removed)...)
			} else {
				row = scope.tx.QueryRowContext(ctx,
					`SELECT EXISTS (SELECT 1 FROM records WHERE tenant_id = $1 AND project_id = $2
					AND type_id = $3 AND attributes->>$4 = ANY($5::text[]))`,
					scope.args(previous.ID, old.ID, removed)...)
			}
			if err := requireNoMatchRow(row, "option_in_use", "已被记录选用的字段选项不可删除"); err != nil {
				return err
			}
		}
	}
	for _, field := range next.Fields {
		if field.HasReadRestrictions() && !oldFields[field.ID].HasReadRestrictions() {
			if err := scope.checkPinnedNodeConditionField(ctx, next.ID, field.ID); err != nil {
				return err
			}
		}
		if oldFields[field.ID].ID == "" {
			if err := scope.checkHistoricalField(ctx, next.ID, field); err != nil {
				return err
			}
		}
		if !field.Required || oldFields[field.ID].Required {
			continue
		}
		valid, err := scope.storedFieldValuesMatch(ctx, next.ID, field, false)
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
	valid, err := scope.storedFieldValuesMatchWith(ctx, typeID, current.ID, true, func(raw json.RawMessage) bool {
		if workitemkit.ValidateSnapshotFieldValue(current, raw) != nil {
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
			if !slices.ContainsFunc(next.Options, func(candidate configengine.Option) bool { return candidate.ID == option.ID }) {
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
	return requireNoMatchRow(scope.tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM project_record_flows flow
			WHERE flow.tenant_id = $1 AND flow.project_id = $2 AND flow.type_id = $3
			AND EXISTS (SELECT 1 FROM records r WHERE (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
				= (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key))
			AND (jsonb_path_exists(flow.snapshot, '$.nodeFlow.edges[*].condition ? (@.fieldId == $field)', jsonb_build_object('field', $4::text))
				OR jsonb_path_exists(flow.snapshot, '$.nodeFlow.nodes[*].assigneeDefaults.rules[*].conditions[*] ? (@.fieldId == $field)',
					jsonb_build_object('field', $4::text))))`,
		scope.args(typeID, fieldID)...), "restricted_pinned_node_condition_field", "已有工作项的固定节点流使用此字段作为分支或默认负责人条件，无法新增读取限制")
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
	if err := requireNoMatchRow(scope.tx.QueryRowContext(ctx,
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
		scope.args(typeID, field.ID, field.Key, field.Kind, string(kinds))...), code, message); err != nil {
		return err
	}
	field.Required = false
	valid, err := scope.storedFieldValuesMatch(ctx, typeID, field, true)
	if err != nil {
		return err
	}
	if !valid {
		return conflict(code, message)
	}
	return nil
}

func (scope configScope) storedFieldValuesMatch(ctx context.Context, typeID string, field Field, onlyPresent bool) (bool, error) {
	return scope.storedFieldValuesMatchWith(ctx, typeID, field.ID, onlyPresent, func(raw json.RawMessage) bool {
		return workitemkit.ValidateSnapshotFieldValue(field, raw) == nil
	})
}

func (scope configScope) storedFieldValuesMatchWith(ctx context.Context, typeID, fieldID string, onlyPresent bool, valid func(json.RawMessage) bool) (bool, error) {
	var rows *sql.Rows
	var err error
	if onlyPresent {
		rows, err = scope.tx.QueryContext(ctx, `SELECT attributes->$4 FROM records
			WHERE tenant_id = $1 AND project_id = $2 AND type_id = $3 AND attributes ? $4`,
			scope.tenant, scope.project, typeID, fieldID)
	} else {
		rows, err = scope.tx.QueryContext(ctx, `SELECT attributes->$4 FROM records
			WHERE tenant_id = $1 AND project_id = $2 AND type_id = $3`,
			scope.tenant, scope.project, typeID, fieldID)
	}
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
		if err := requireNoMatchRow(scope.tx.QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM record_links l
			JOIN records target ON (target.tenant_id, target.project_id, target.id) = (l.tenant_id, l.project_id, l.target_id)
			WHERE l.tenant_id = $1 AND l.project_id = $2 AND l.relation_id = $3
			  AND (target.attributes->>$4) IS DISTINCT FROM $5)`,
			scope.args(next.ID, next.TargetFieldID, next.TargetOptionID)...), "relation_filter_in_use", "新分类规则与已有关系记录冲突"); err != nil {
			return err
		}
	}
	if next.SourceMax != nil && (previous.SourceMax == nil || *previous.SourceMax != *next.SourceMax) {
		if err := requireNoMatchRow(scope.tx.QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM record_links WHERE tenant_id = $1 AND project_id = $2 AND relation_id = $3
			GROUP BY source_id HAVING COUNT(*) > $4)`,
			scope.args(next.ID, *next.SourceMax)...), "relation_limit_in_use", "来源侧数量限制与已有关系记录冲突"); err != nil {
			return err
		}
	}
	if !next.Hierarchy && next.TargetMax != nil && (previous.TargetMax == nil || *previous.TargetMax != *next.TargetMax) {
		if err := requireNoMatchRow(scope.tx.QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM record_links WHERE tenant_id = $1 AND project_id = $2 AND relation_id = $3
			GROUP BY target_id HAVING COUNT(*) > $4)`,
			scope.args(next.ID, *next.TargetMax)...), "relation_limit_in_use", "目标侧数量限制与已有关系记录冲突"); err != nil {
			return err
		}
	}
	return nil
}

func (scope configScope) checkPinnedAttachmentForms(ctx context.Context, typeID, retiringFieldID, restoringRecordID string) error {
	rows, err := scope.tx.QueryContext(ctx, `SELECT flow.snapshot, r.status, blocked.forms,
		COALESCE((SELECT jsonb_agg(jsonb_build_object('nodeId', attempt.node_id, 'state', attempt.snapshot->'state',
			'selectedSuccessorIds', attempt.snapshot->'selectedSuccessorIds')) FROM record_node_attempts attempt
			WHERE (attempt.tenant_id, attempt.project_id, attempt.record_id) = (r.tenant_id, r.project_id, r.id)
			AND attempt.current_node_id IS NOT NULL AND flow.snapshot ? 'nodeFlow'), '[]'::jsonb)
	FROM records r JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
		= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
	JOIN LATERAL (
		SELECT jsonb_agg(DISTINCT form.id) AS forms
		FROM jsonb_each(COALESCE(flow.snapshot->'forms', '{}'::jsonb)) AS form(id, definition)
		CROSS JOIN LATERAL jsonb_array_elements(form.definition->'fields') AS field(definition)
		CROSS JOIN LATERAL (SELECT r.attributes->(field.definition->>'id') AS ids) prefill
		WHERE field.definition->>'kind' = $6 AND field.definition->'required' = 'true'::jsonb
		AND (CASE WHEN $4 <> '' THEN field.definition->>'id' = $4 ELSE NOT EXISTS (
			SELECT 1 FROM field_defs current_field WHERE (current_field.tenant_id, current_field.project_id, current_field.type_id, current_field.id)
				= (r.tenant_id, r.project_id, r.type_id, field.definition->>'id') AND current_field.kind = $6) END)
		AND NOT (CASE WHEN jsonb_typeof(prefill.ids) = 'array' THEN
			jsonb_array_length(prefill.ids) BETWEEN 1 AND $7
			AND jsonb_array_length(prefill.ids) = (SELECT count(*) FROM record_file_bindings a
				WHERE (a.tenant_id, a.project_id, a.record_id, a.field_id) = (r.tenant_id, r.project_id, r.id, field.definition->>'id')
				AND prefill.ids ? a.file_id::text)
			ELSE false END)
	) blocked ON blocked.forms IS NOT NULL
	WHERE (r.tenant_id, r.project_id, r.type_id) = ($1, $2, $3)
		AND (CASE WHEN $5::uuid IS NULL THEN r.archived_at IS NULL AND r.deleted_at IS NULL ELSE r.id = $5 END)`,
		scope.tenant, scope.project, typeID, retiringFieldID,
		sql.NullString{String: restoringRecordID, Valid: restoringRecordID != ""}, workitemkit.AttachmentFieldKind, workitemkit.MaxRecordAttachments)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var rawFlow, rawForms, rawAttempts []byte
		var status string
		if err := rows.Scan(&rawFlow, &status, &rawForms, &rawAttempts); err != nil {
			return err
		}
		var flow workitemkit.RecordFlowSnapshot
		var forms []string
		var attempts []configengine.RecordNodeAttempt
		if err := json.Unmarshal(rawFlow, &flow); err != nil {
			return err
		}
		if err := json.Unmarshal(rawForms, &forms); err != nil {
			return err
		}
		if err := json.Unmarshal(rawAttempts, &attempts); err != nil {
			return err
		}
		blocked := make(map[string]bool, len(forms))
		for _, form := range forms {
			blocked[form] = true
		}
		if configengine.PinnedAttachmentFormReachable(flow, status, workitemkit.RecordNodeState{Attempts: attempts}, blocked) {
			return conflict("pinned_attachment_field_in_use", "工作项的固定流程仍需要当前附件字段。请保留字段或完成该流程后再修改配置或恢复工作项")
		}
	}
	return rows.Err()
}

func (scope configScope) checkPinnedNodeWorkTimeTracking(ctx context.Context, typeIDs []string) error {
	if len(typeIDs) == 0 {
		return nil
	}
	return requireNoMatchRow(scope.tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM project_record_flows flow
			WHERE (flow.tenant_id,flow.project_id)=($1,$2) AND flow.type_id=ANY($3::text[])
			AND (flow.snapshot #> '{nodeFlow,nodes}') @> '[{"requireActualWorkTime":true}]'::jsonb
			AND EXISTS (SELECT 1 FROM records r WHERE (r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
				= (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)))`,
		scope.args(typeIDs)...), "work_time_tracking_required_by_pinned_flow", "已有工作项的固定节点流程要求登记实际工时，不能关闭节点工时登记")
}

func (scope configScope) checkRecordHierarchyPublication(ctx context.Context, previous, next []Relation) error {
	old := indexBy(previous, func(relation Relation) string { return relation.ID })
	var hierarchical []string
	var promoted bool
	for _, relation := range next {
		if relation.Hierarchy {
			hierarchical = append(hierarchical, relation.ID)
			promoted = promoted || !old[relation.ID].Hierarchy
		}
	}
	if !promoted {
		return nil
	}
	var multipleParents, cycle, tooDeep bool
	err := scope.tx.QueryRowContext(ctx, `WITH RECURSIVE hierarchy_edges AS MATERIALIZED (
		SELECT source_id, target_id FROM record_links
		WHERE (tenant_id, project_id)=($1,$2) AND relation_id=ANY($3::text[])
	), multiple_parents AS (
		SELECT EXISTS (SELECT 1 FROM hierarchy_edges GROUP BY target_id HAVING count(*) > 1) AS present
	), ancestors(ancestor_id, visited, depth, cycle) AS (
		SELECT source_id, ARRAY[target_id, source_id], 1, false
		FROM hierarchy_edges WHERE NOT (SELECT present FROM multiple_parents)
		UNION ALL
		SELECT edge.source_id, walk.visited || edge.source_id, walk.depth + 1, edge.source_id=ANY(walk.visited)
		FROM ancestors walk JOIN hierarchy_edges edge ON edge.target_id=walk.ancestor_id
		WHERE walk.depth <= $4 AND NOT walk.cycle
	)
	SELECT (SELECT present FROM multiple_parents),
		EXISTS(SELECT 1 FROM ancestors WHERE cycle),
		EXISTS(SELECT 1 FROM ancestors WHERE depth > $4)`, scope.args(hierarchical, configengine.MaxRecordHierarchyDepth)...).
		Scan(&multipleParents, &cycle, &tooDeep)
	if err != nil {
		return err
	}
	switch {
	case multipleParents:
		return conflict("record_hierarchy_parent_exists", "已有链接会为同一工作项建立多个父项")
	case cycle:
		return conflict("record_hierarchy_cycle", "已有链接会形成父子循环")
	case tooDeep:
		return conflict("record_hierarchy_too_deep", "已有链接会超过父子层级深度上限")
	}
	return nil
}

func scanSavedViewRow(row scanner, withAccessMode bool) (viewskit.SavedView, error) {
	var view viewskit.SavedView
	var revision int64
	var raw []byte
	targets := []any{&view.ID, &revision, &raw}
	if withAccessMode {
		targets = append(targets, &view.AccessMode)
	}
	if err := row.Scan(targets...); err != nil {
		return viewskit.SavedView{}, err
	}
	var settings configengine.StoredProjectViewSettings
	if err := json.Unmarshal(raw, &settings); err != nil {
		return viewskit.SavedView{}, err
	}
	view.ViewInput, view.TreeBinding = settings.ViewInput, settings.TreeBinding
	view.RecordIDs, view.Access = nil, nil
	configengine.NormalizeStoredProjectView(&view)
	view.Revision = revision
	return view, nil
}

func readTemplateUpgradeProjectViewsTx(ctx context.Context, scope configScope) ([]viewskit.SavedView, error) {
	rows, err := scope.tx.QueryContext(ctx, `SELECT id, revision, settings, access_mode FROM project_views
		WHERE (tenant_id,project_id)=($1,$2) AND visibility='shared' AND deleted_at IS NULL ORDER BY id`, scope.args()...)
	return querySpaceRows(rows, err, func(row scanner) (viewskit.SavedView, error) {
		return scanSavedViewRow(row, true)
	})
}

func readViewCatalogAtReleaseTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, views []viewskit.SavedView, types map[string]Type, definition *ProjectDefinition) (configengine.ViewCatalog, error) {
	return readViewCatalogAtRelease(ctx, tx, tenantID, projectID, views, types, definition, false)
}

func readViewCatalogAtRelease(ctx context.Context, tx *sql.Tx, tenantID, projectID string, views []viewskit.SavedView, types map[string]Type, definition *ProjectDefinition, requireReferencedHistory bool) (configengine.ViewCatalog, error) {
	result := configengine.ViewCatalog{Definition: definition, Types: types, WorkflowStatuses: configengine.ViewWorkflowStatuses(definition)}
	var withAssignee bool
	var lineIDs []string
	var unresolved []string
	for _, view := range views {
		withAssignee = withAssignee || view.AssigneeID != "" || len(view.Schedule.Assignees()) != 0
		if view.BusinessLineFilter != nil {
			lineIDs = append(lineIDs, view.BusinessLineFilter.LineIDs...)
		}
		kind, ok := result.Types[view.TypeID]
		if ok && view.StatusID != "" && !configengine.WorkflowHasStatus(kind.Workflow, view.StatusID) && !result.WorkflowStatuses[view.TypeID][view.StatusID] {
			unresolved = append(unresolved, view.TypeID)
		}
	}
	if len(unresolved) > 0 {
		historical, err := historicalViewStatusesTx(ctx, tx, tenantID, projectID, unresolved, requireReferencedHistory)
		if err != nil {
			return configengine.ViewCatalog{}, err
		}
		result.Historical = historical
	}
	if withAssignee {
		rows, err := tx.QueryContext(ctx, `SELECT member_id FROM project_members WHERE tenant_id = $1 AND project_id = $2`, tenantID, projectID)
		members, err := querySpaceRows(rows, err, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		})
		if err != nil {
			return configengine.ViewCatalog{}, err
		}
		result.Members = make(map[string]bool, len(members))
		for _, id := range members {
			result.Members[id] = true
		}
	}
	if len(lineIDs) > 0 {
		rows, err := tx.QueryContext(ctx, `SELECT line.id FROM projects project JOIN space_business_lines line
			ON (line.tenant_id, line.space_id) = (project.tenant_id, project.space_id)
			WHERE (project.tenant_id, project.id) = ($1, $2) AND line.id = ANY($3::text[])`,
			tenantID, projectID, lineIDs)
		lines, err := querySpaceRows(rows, err, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		})
		if err != nil {
			return configengine.ViewCatalog{}, err
		}
		result.BusinessLineIDs = make(map[string]bool, len(lines))
		for _, id := range lines {
			result.BusinessLineIDs[id] = true
		}
	}
	return result, nil
}

func historicalViewStatusesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, typeIDs []string, requireReferencedHistory bool) (map[string]map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT flow.type_id, status.item->>'id'
		FROM project_record_flows flow
		CROSS JOIN LATERAL jsonb_array_elements(COALESCE(flow.snapshot->'statuses', '[]'::jsonb)) status(item)
		WHERE flow.tenant_id = $1 AND flow.project_id = $2 AND flow.type_id = ANY($3::text[])
			AND status.item->>'id' IS NOT NULL
			AND (NOT $4::boolean OR EXISTS (SELECT 1 FROM records r WHERE
				(r.tenant_id,r.project_id,r.type_id,r.flow_config_revision,r.flow_key)=
				(flow.tenant_id,flow.project_id,flow.type_id,flow.config_revision,flow.flow_key) AND r.archived_at IS NULL))`,
		tenantID, projectID, typeIDs, requireReferencedHistory)
	type statusPair struct{ typeID, statusID string }
	pairs, err := querySpaceRows(rows, err, func(row scanner) (statusPair, error) {
		var p statusPair
		err := row.Scan(&p.typeID, &p.statusID)
		return p, err
	})
	if err != nil {
		return nil, err
	}
	result := make(map[string]map[string]bool)
	for _, pair := range pairs {
		if result[pair.typeID] == nil {
			result[pair.typeID] = make(map[string]bool)
		}
		result[pair.typeID][pair.statusID] = true
	}
	return result, nil
}

func (scope configScope) checkModuleDefaultViews(ctx context.Context, previous, next ProjectConfig, prior, target *ProjectDefinition) error {
	ids := configengine.ModuleDefaultViewIDs(next.Modules)
	if len(ids) == 0 {
		return nil
	}
	rows, err := scope.tx.QueryContext(ctx, `SELECT id, revision, settings FROM project_views
		WHERE tenant_id = $1 AND project_id = $2 AND visibility = 'shared' AND deleted_at IS NULL AND id = ANY($3::text[])`,
		scope.args(ids)...)
	views, err := querySpaceRows(rows, err, func(row scanner) (viewskit.SavedView, error) {
		return scanSavedViewRow(row, false)
	})
	if err != nil {
		return err
	}
	byID := indexBy(views, func(view viewskit.SavedView) string { return view.ID })
	for _, module := range next.Modules {
		if module.DefaultViewID != "" && byID[module.DefaultViewID].TypeID != module.TypeID {
			return invalid("invalid_module_default_view", fmt.Sprintf("模块「%s」的默认视图须为本项目内同类型的共享视图", module.Name))
		}
	}
	nextCatalog, err := readViewCatalogAtReleaseTx(ctx, scope.tx, scope.tenant, scope.project, views,
		indexBy(next.Types, func(kind Type) string { return kind.ID }), target)
	if err != nil {
		return err
	}
	oldModules := indexBy(previous.Modules, func(module Module) string { return module.ID })
	var oldCatalog *configengine.ViewCatalog
	for _, module := range next.Modules {
		if module.DefaultViewID == "" {
			continue
		}
		view := byID[module.DefaultViewID]
		nextErr := nextCatalog.ValidateSaved(view)
		if nextErr == nil {
			continue
		}
		old := oldModules[module.ID]
		if old.TypeID == module.TypeID && old.DefaultViewID == module.DefaultViewID {
			if configengine.IsStaleProjectTreeView(nextErr) {
				continue
			}
			if oldCatalog == nil {
				catalog, err := readViewCatalogAtReleaseTx(ctx, scope.tx, scope.tenant, scope.project, views,
					indexBy(previous.Types, func(kind Type) string { return kind.ID }), prior)
				if err != nil {
					return err
				}
				oldCatalog = &catalog
			}
			if oldCatalog.ValidateSaved(view) != nil {
				continue
			}
		}
		return invalid("invalid_module_default_view", fmt.Sprintf("模块「%s」的默认视图已失效，请更新或解除绑定", module.Name))
	}
	return nil
}

func (scope configScope) checkDefinitionViews(ctx context.Context, previous, next ProjectConfig, prior, target *ProjectDefinition) error {
	rows, err := scope.tx.QueryContext(ctx, `SELECT id, revision, settings FROM project_views
		WHERE tenant_id = $1 AND project_id = $2 AND visibility = 'shared' AND deleted_at IS NULL
		ORDER BY id`, scope.args()...)
	views, err := querySpaceRows(rows, err, func(row scanner) (viewskit.SavedView, error) {
		return scanSavedViewRow(row, false)
	})
	if err != nil || len(views) == 0 {
		return err
	}
	oldCatalog, err := readViewCatalogAtReleaseTx(ctx, scope.tx, scope.tenant, scope.project, views,
		indexBy(previous.Types, func(kind Type) string { return kind.ID }), prior)
	if err != nil {
		return err
	}
	nextCatalog, err := readViewCatalogAtReleaseTx(ctx, scope.tx, scope.tenant, scope.project, views,
		indexBy(next.Types, func(kind Type) string { return kind.ID }), target)
	if err != nil {
		return err
	}
	for _, view := range views {
		nextErr := nextCatalog.ValidateSaved(view)
		if oldCatalog.ValidateSaved(view) == nil && nextErr != nil && !configengine.IsStaleProjectTreeView(nextErr) {
			return conflict("project_view_incompatible_with_definition", "新配置会使项目视图「"+view.Name+"」失效，请先修复该视图")
		}
		if err := nextCatalog.ValidateCriteriaAudience(view.ViewInput); err != nil {
			return err
		}
		if view.Mode == configengine.ProjectViewModeTree {
			if tree, err := configengine.ResolveProjectTreeView(target, view); err == nil {
				if err := nextCatalog.ValidateTreeCriteriaAudience(tree, view.ViewInput); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (scope configScope) checkTemplateUpgradeViews(ctx context.Context, previousConfig, nextConfig ProjectConfig,
	prior, target *ProjectDefinition, previous []viewskit.SavedView, nextViews []TemplateViewSnapshot,
) error {
	previousByID := indexBy(previous, func(view viewskit.SavedView) string { return view.ID })
	next := make([]viewskit.SavedView, 0, len(nextViews))
	byID := make(map[string]viewskit.SavedView, len(nextViews))
	for _, view := range nextViews {
		item := viewskit.SavedView{ID: view.SourceID, ViewInput: view.ViewInput}
		if item.ID == "" || byID[item.ID].ID != "" || item.Visibility != "shared" || item.Access != nil || item.RecordIDs != nil {
			return invalid("invalid_template_upgrade_view", "模板升级包含无效的共享视图设置")
		}
		binding, err := configengine.TemplateUpgradeTreeViewBinding(target, previousByID[item.ID], item.ViewInput)
		if err != nil {
			return err
		}
		item.TreeBinding = binding
		byID[item.ID] = item
		next = append(next, item)
	}
	previousCatalog, err := readViewCatalogAtReleaseTx(ctx, scope.tx, scope.tenant, scope.project, previous,
		indexBy(previousConfig.Types, func(kind Type) string { return kind.ID }), prior)
	if err != nil {
		return err
	}
	nextCatalog, err := readViewCatalogAtReleaseTx(ctx, scope.tx, scope.tenant, scope.project, next,
		indexBy(nextConfig.Types, func(kind Type) string { return kind.ID }), target)
	if err != nil {
		return err
	}
	for _, view := range next {
		old := previousByID[view.ID]
		old.Revision = 0
		unchanged := old.ID != "" && sameDefinition(old.ViewInput, view.ViewInput)
		if old.ID != "" && (old.Scope != view.Scope || (old.Scope == configengine.ViewScopeFixed && old.TypeID != view.TypeID)) {
			return conflict("immutable_template_upgrade_view_scope", "模板升级不能改变共享视图的范围方式或固定范围的工作项类型")
		}
		if err := nextCatalog.ValidateCriteriaAudience(view.ViewInput); err != nil {
			return err
		}
		nextErr := nextCatalog.ValidateSaved(view)
		if nextErr != nil && (!unchanged || (!configengine.IsStaleProjectTreeView(nextErr) && previousCatalog.ValidateSaved(old) == nil)) {
			return conflict("invalid_template_upgrade_view", "共享视图「"+view.Name+"」与升级后的项目定义不兼容")
		}
		if old.ID == "" && configengine.NormalizeTemplateViewScope(&view.ViewInput) != nil {
			return invalid("invalid_template_upgrade_view", "新增模板视图只能使用可移植的条件范围")
		}
	}
	if err := scope.checkTemplateUpgradeViewRetirements(ctx, previous, byID); err != nil {
		return err
	}
	previousModules := indexBy(previousConfig.Modules, func(module Module) string { return module.ID })
	for _, module := range nextConfig.Modules {
		if module.DefaultViewID == "" {
			continue
		}
		view := byID[module.DefaultViewID]
		if view.ID == "" || view.TypeID != module.TypeID {
			return invalid("invalid_module_default_view", "模块「"+module.Name+"」的默认视图须为本项目内同类型的共享视图")
		}
		nextErr := nextCatalog.ValidateSaved(view)
		if nextErr != nil {
			oldModule, oldView := previousModules[module.ID], previousByID[view.ID]
			if oldModule.TypeID != module.TypeID || oldModule.DefaultViewID != view.ID ||
				(!configengine.IsStaleProjectTreeView(nextErr) && previousCatalog.ValidateSaved(oldView) == nil) {
				return invalid("invalid_module_default_view", "模块「"+module.Name+"」需要可用的默认视图")
			}
		}
	}
	return nil
}

func (scope configScope) checkTemplateUpgradeViewRetirements(ctx context.Context, previous []viewskit.SavedView, next map[string]viewskit.SavedView) error {
	var retiring []string
	for _, view := range previous {
		if next[view.ID].ID != "" {
			continue
		}
		if view.AccessMode == "restricted" || view.Scope == configengine.ViewScopeFixed {
			return conflict("template_upgrade_view_in_use", "保留带有本地授权或固定范围的共享视图")
		}
		retiring = append(retiring, view.ID)
	}
	if len(retiring) == 0 {
		return nil
	}
	return requireNoMatchRow(scope.tx.QueryRowContext(ctx,
		`SELECT EXISTS (
			SELECT 1 FROM project_view_member_grants WHERE (tenant_id,project_id)=($1,$2) AND view_id=ANY($3::text[])
			UNION ALL
			SELECT 1 FROM project_view_group_grants WHERE (tenant_id,project_id)=($1,$2) AND view_id=ANY($3::text[])
		)`, scope.args(retiring)...), "template_upgrade_view_in_use", "保留带有本地授权的共享视图")
}

type reuseComponentState struct {
	source, local ProjectTemplateImportReference
	key           string
	claimed       bool
}

func (scope configScope) retainRetiredReviewComponents(ctx context.Context, primaryTypeID string,
	current, source map[ProjectTemplateImportReference]configengine.ImportComponent, mappings []reuseComponentState,
) (map[ProjectTemplateImportReference]bool, error) {
	offClosure := make(map[ProjectTemplateImportReference]bool)
	claimed := make(map[ProjectTemplateImportReference]bool, len(mappings))
	var types []string
	var reviewRoots []ProjectTemplateImportReference
	for _, mapping := range mappings {
		if !mapping.claimed {
			continue
		}
		claimed[mapping.local] = true
		if _, retainedBySource := source[mapping.source]; retainedBySource {
			continue
		}
		offClosure[mapping.local] = true
		if mapping.source.Kind == configengine.ProjectDefinitionType && mapping.source.ID != primaryTypeID {
			types = append(types, mapping.local.ID)
			reviewRoots = append(reviewRoots, mapping.local)
		}
		if mapping.source.Kind == configengine.ProjectDefinitionReviewElement {
			reviewRoots = append(reviewRoots, mapping.local)
		}
	}
	var issueRelations []string
	for ref, component := range current {
		workflow, isWorkflow := component.Definition.(ProjectWorkflow)
		if !claimed[ref] || !isWorkflow || workflow.NodeFlow == nil {
			continue
		}
		for _, node := range workflow.NodeFlow.Nodes {
			if node.Issues == nil {
				continue
			}
			relation := ProjectTemplateImportReference{Kind: configengine.ProjectDefinitionRelation, ID: node.Issues.RelationID}
			if offClosure[relation] {
				issueRelations = append(issueRelations, relation.ID)
				reviewRoots = append(reviewRoots, relation)
			}
		}
	}
	if len(reviewRoots) == 0 {
		return nil, nil
	}
	var used []ProjectTemplateImportReference
	if len(types) > 0 {
		rows, err := scope.tx.QueryContext(ctx, `SELECT DISTINCT type_id FROM records
			WHERE (tenant_id,project_id)=($1,$2) AND type_id=ANY($3::text[])`, scope.args(types)...)
		used, err = querySpaceRows(rows, err, func(row scanner) (ProjectTemplateImportReference, error) {
			ref := ProjectTemplateImportReference{Kind: configengine.ProjectDefinitionType}
			err := row.Scan(&ref.ID)
			return ref, err
		})
		if err != nil {
			return nil, err
		}
	}
	if len(issueRelations) > 0 {
		rows, err := scope.tx.QueryContext(ctx, `SELECT relation_id FROM record_review_issues
			WHERE (tenant_id,project_id)=($1,$2) AND relation_id=ANY($3::text[])
			UNION SELECT relation_id FROM record_links
			WHERE (tenant_id,project_id)=($1,$2) AND relation_id=ANY($3::text[])`, scope.args(issueRelations)...)
		relations, err := querySpaceRows(rows, err, func(row scanner) (ProjectTemplateImportReference, error) {
			ref := ProjectTemplateImportReference{Kind: configengine.ProjectDefinitionRelation}
			err := row.Scan(&ref.ID)
			return ref, err
		})
		if err != nil {
			return nil, err
		}
		used = append(used, relations...)
	}
	reviewDependencies := retiredReuseClosure(current, offClosure, reviewRoots)
	for ref, component := range current {
		if !claimed[ref] {
			for _, dependency := range component.Dependencies {
				if reviewDependencies[dependency] {
					used = append(used, dependency)
				}
			}
		}
	}
	return retiredReuseClosure(current, offClosure, used), nil
}

func retiredReuseClosure(current map[ProjectTemplateImportReference]configengine.ImportComponent,
	offClosure map[ProjectTemplateImportReference]bool, pending []ProjectTemplateImportReference,
) map[ProjectTemplateImportReference]bool {
	retained := make(map[ProjectTemplateImportReference]bool)
	for i := 0; i < len(pending); i++ {
		ref := pending[i]
		if !offClosure[ref] || retained[ref] {
			continue
		}
		retained[ref] = true
		pending = append(pending, current[ref].Dependencies...)
	}
	return retained
}

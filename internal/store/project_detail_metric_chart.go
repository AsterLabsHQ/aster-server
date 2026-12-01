package store

import (
	"context"
	"database/sql"
	"maps"
	"slices"
	"strings"
)

const MaxProjectDetailMetricCharts = 50

const (
	projectDetailMetricHierarchyChildren = "hierarchy_children"
	projectDetailMetricRelation          = "relation"
	projectDetailMetricNodeSubtasks      = "node_subtasks"
)

type ProjectDetailMetricChart struct {
	Key        string                    `json:"key"`
	Name       string                    `json:"name"`
	Source     ProjectDetailMetricSource `json:"source"`
	Query      PanoramaMetricQueryInput  `json:"query"`
	Display    MetricChartDisplay        `json:"display"`
	UpdateMode string                    `json:"updateMode,omitempty"`
}

type ProjectDetailMetricSource struct {
	Kind       string `json:"kind"`
	TypeID     string `json:"typeId,omitempty"`
	RelationID string `json:"relationId,omitempty"`
	Direction  string `json:"direction,omitempty"`
	WorkflowID string `json:"workflowId,omitempty"`
	NodeID     string `json:"nodeId,omitempty"`
}

func normalizeProjectDetailMetricCharts(charts []ProjectDetailMetricChart) ([]ProjectDetailMetricChart, error) {
	if len(charts) > MaxProjectDetailMetricCharts {
		return nil, invalid("invalid_project_detail_metric_chart", "每个工作项类型最多配置 50 张详情图表")
	}
	if len(charts) == 0 {
		return nil, nil
	}
	charts = slices.Clone(charts)
	keys := make(map[string]bool, len(charts))
	for i := range charts {
		chart := &charts[i]
		chart.Name = strings.TrimSpace(chart.Name)
		if !configIdentifier.MatchString(chart.Key) || keys[chart.Key] || !configText(chart.Name, 120) {
			return nil, invalid("invalid_project_detail_metric_chart", "详情图表须使用有效且不重复的键和 1 至 120 字的名称")
		}
		keys[chart.Key] = true
		if err := validateProjectDetailMetricSourceShape(chart.Source); err != nil {
			return nil, err
		}
		query, err := normalizePanoramaMetricQuery(chart.Query)
		if err != nil {
			return nil, err
		}
		if query.Object != "" {
			return nil, invalid("invalid_project_detail_metric_chart", "详情图表只能统计所选范围的工作项记录")
		}
		display, err := normalizeMetricChartDisplay(chart.Display, query)
		if err != nil {
			return nil, err
		}
		chart.Query, chart.Display = query, display
		chart.UpdateMode, err = normalizeMetricChartUpdateMode(chart.UpdateMode)
		if err != nil {
			return nil, err
		}
	}
	return charts, nil
}

func validateProjectDetailMetricSourceShape(source ProjectDetailMetricSource) error {
	optionalType := source.TypeID == "" || configIdentifier.MatchString(source.TypeID)
	switch source.Kind {
	case projectDetailMetricHierarchyChildren:
		if optionalType && source.RelationID == "" && source.Direction == "" && source.WorkflowID == "" && source.NodeID == "" {
			return nil
		}
	case projectDetailMetricRelation:
		if source.TypeID == "" && configIdentifier.MatchString(source.RelationID) &&
			(source.Direction == "forward" || source.Direction == "reverse") && source.WorkflowID == "" && source.NodeID == "" {
			return nil
		}
	case projectDetailMetricNodeSubtasks:
		if optionalType && configIdentifier.MatchString(source.WorkflowID) && configIdentifier.MatchString(source.NodeID) &&
			source.RelationID == "" && source.Direction == "" {
			return nil
		}
	}
	return invalid("invalid_project_detail_metric_source", "详情图表须选择直接子项、关联关系及方向，或所属流程的节点子任务")
}

func projectDetailMetricSourceTypeIDs(definition ProjectDefinition, anchorType ProjectWorkItemType, source ProjectDetailMetricSource) ([]string, error) {
	if err := validateProjectDetailMetricSourceShape(source); err != nil {
		return nil, err
	}
	types := indexBy(definition.Types, func(kind ProjectWorkItemType) string { return kind.ID })
	switch source.Kind {
	case projectDetailMetricHierarchyChildren:
		if source.TypeID != "" {
			if _, ok := types[source.TypeID]; !ok {
				return nil, invalid("invalid_project_detail_metric_source", "请选择已定义的子工作项类型")
			}
			return []string{source.TypeID}, nil
		}
		children := make(map[string]bool)
		for _, relation := range definition.Relations {
			if relation.Hierarchy && relation.SourceTypeID == anchorType.ID {
				if _, ok := types[relation.TargetTypeID]; ok {
					children[relation.TargetTypeID] = true
				}
			}
		}
		return slices.Sorted(maps.Keys(children)), nil
	case projectDetailMetricRelation:
		for _, relation := range definition.Relations {
			if relation.ID != source.RelationID {
				continue
			}
			from, to := relation.SourceTypeID, relation.TargetTypeID
			if source.Direction == "reverse" {
				from, to = to, from
			}
			if from == anchorType.ID {
				if _, ok := types[to]; ok {
					return []string{to}, nil
				}
			}
			break
		}
		return nil, invalid("invalid_project_detail_metric_source", "关联关系及方向须由当前工作项类型指向已定义的工作项类型")
	case projectDetailMetricNodeSubtasks:
		if !projectDetailMetricTaskNodeExists(definition.Workflows, anchorType.WorkflowIDs, source.WorkflowID, source.NodeID) {
			return nil, invalid("invalid_project_detail_metric_source", "节点须属于当前工作项类型已绑定的流程，且不可自动完成")
		}
		if source.TypeID != "" {
			if !types[source.TypeID].IsTask {
				return nil, invalid("invalid_project_detail_metric_source", "请选择已定义的任务类型")
			}
			return []string{source.TypeID}, nil
		}
		ids := make([]string, 0, len(types))
		for _, kind := range definition.Types {
			if kind.IsTask {
				ids = append(ids, kind.ID)
			}
		}
		slices.Sort(ids)
		return ids, nil
	default:
		return nil, invalid("invalid_project_detail_metric_source", "度量图表的数据源无效")
	}
}

func projectDetailMetricTaskNodeExists(workflows []ProjectWorkflow, bound []string, workflowID, nodeID string) bool {
	if !slices.Contains(bound, workflowID) {
		return false
	}
	for _, workflow := range workflows {
		if workflow.ID == workflowID && workflow.NodeFlow != nil {
			return slices.ContainsFunc(workflow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool {
				return node.ID == nodeID && node.Completion != automaticNodeCompletion
			})
		}
	}
	return false
}

func validatePublishedProjectDetailMetricChart(definition ProjectDefinition, anchorType ProjectWorkItemType, chart ProjectDetailMetricChart) error {
	targets, err := projectDetailMetricSourceTypeIDs(definition, anchorType, chart.Source)
	if err != nil {
		return err
	}
	requested := panoramaMetricColumnIDs(chart.Query)
	if len(requested) != 0 && ((chart.Source.TypeID == "" && chart.Source.Kind != projectDetailMetricRelation) || len(targets) != 1) {
		return invalid("invalid_project_detail_metric_field", "使用字段的详情图表须选择一个确定的来源工作项类型")
	}
	kinds := make(map[string]string, len(requested))
	if len(requested) != 0 {
		fields := indexBy(definition.Fields, func(field ProjectField) string { return field.ID })
		for _, kind := range definition.Types {
			if kind.ID != targets[0] {
				continue
			}
			for _, binding := range kind.FieldBindings {
				if field, ok := fields[binding.FieldID]; ok && slices.Contains(requested, binding.FieldID) {
					kinds[field.ID] = panoramaFieldKind(binding.asProjectField(field))
				}
			}
			break
		}
	}
	if _, _, err := resolvePanoramaMetricColumns(chart.Query, kinds); err != nil {
		return invalid("invalid_project_detail_metric_field", "详情图表的分组、统计和筛选须引用来源类型支持的已绑定字段")
	}
	return nil
}

// The project lock and definition publication transaction serialize allocation.
// Unused keys stay reserved as long as the owning type exists.
func (scope configScope) persistProjectDetailMetricChartIDs(ctx context.Context, definition ProjectDefinition) error {
	var types, keys, ids []string
	for _, kind := range definition.Types {
		for _, chart := range kind.DetailMetricCharts {
			id, err := newSystemID()
			if err != nil {
				return err
			}
			types, keys, ids = append(types, kind.ID), append(keys, chart.Key), append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return scope.exec(ctx, `INSERT INTO project_type_detail_chart_ids (tenant_id,project_id,type_id,chart_key,id)
		SELECT $1,$2,chart.type_id,chart.chart_key,chart.id
		FROM unnest($3::text[],$4::text[],$5::uuid[]) AS chart(type_id,chart_key,id)
		ON CONFLICT (tenant_id,project_id,type_id,chart_key) DO NOTHING`, types, keys, ids)
}

func loadProjectDetailMetricChartIDs(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT chart_key,id FROM project_type_detail_chart_ids
		WHERE (tenant_id,project_id,type_id)=($1,$2,$3)`, tenantID, projectID, typeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make(map[string]string)
	for rows.Next() {
		var key, id string
		if err := rows.Scan(&key, &id); err != nil {
			return nil, err
		}
		ids[key] = id
	}
	return ids, rows.Err()
}

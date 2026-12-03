package store

import (
	"slices"
	"strings"
)

type ProjectRollup struct {
	ID           string             `json:"id"`
	Name         string             `json:"name"`
	SourceTypeID string             `json:"sourceTypeId"`
	Path         []ProjectRollupHop `json:"path"`
	Operation    string             `json:"operation"`
	FieldID      string             `json:"fieldId,omitempty"`
}

type ProjectRollupHop struct {
	Kind        string   `json:"kind,omitempty"`
	RelationID  string   `json:"relationId,omitempty"`
	RelationIDs []string `json:"relationIds,omitempty"`
	Direction   string   `json:"direction,omitempty"`
	TypeID      string   `json:"typeId,omitempty"`
}

const (
	rollupCount          = "count"
	rollupSum            = "sum"
	rollupStatusCount    = "status_counts"
	rollupChildrenHop    = "children"
	rollupDescendantsHop = "descendants"
	rollupForward        = "forward"
	rollupReverse        = "reverse"
	maxProjectRollups    = 40
	maxProjectRollupHops = 4
	maxRollupRelations   = 150
)

func normalizeProjectRollups(rollups []ProjectRollup) error {
	if len(rollups) > maxProjectRollups {
		return invalid("invalid_project_rollup", "一个空间最多设置 40 个关联汇总")
	}
	seen := make(map[string]bool, len(rollups))
	for i := range rollups {
		rollup := &rollups[i]
		rollup.Name = strings.TrimSpace(rollup.Name)
		if !configIdentifier.MatchString(rollup.ID) || seen[rollup.ID] || !configText(rollup.Name, 120) ||
			!configIdentifier.MatchString(rollup.SourceTypeID) || len(rollup.Path) < 1 || len(rollup.Path) > maxProjectRollupHops {
			return invalid("invalid_project_rollup", "关联汇总须有有效且唯一的标识、名称、起始类型和 1 至 4 跳的路径")
		}
		seen[rollup.ID] = true
		switch rollup.Operation {
		case rollupCount, rollupStatusCount:
			if rollup.FieldID != "" {
				return invalid("invalid_project_rollup_field", "记录计数和状态分类计数无需指定字段")
			}
		case rollupSum:
			if !configIdentifier.MatchString(rollup.FieldID) {
				return invalid("invalid_project_rollup_field", "数值求和须指定有效的字段标识")
			}
		default:
			return invalid("invalid_project_rollup", "汇总方式须为计数、数值求和或状态分类计数")
		}
		for j := range rollup.Path {
			hop := &rollup.Path[j]
			switch hop.Kind {
			case rollupChildrenHop:
				if !configIdentifier.MatchString(hop.TypeID) || hop.RelationID != "" || hop.RelationIDs != nil || hop.Direction != "" {
					return invalid("invalid_project_rollup_path", "子任务路径只可指定子任务类型")
				}
			case rollupDescendantsHop:
				if hop.RelationID != "" || hop.Direction != "" || hop.TypeID != "" ||
					len(hop.RelationIDs) == 0 || !validDefinitionIDs(hop.RelationIDs, maxRollupRelations) {
					return invalid("invalid_project_rollup_path", "后代路径须指定 1 至 150 个不重复的层级关系")
				}
				hop.RelationIDs = slices.Sorted(slices.Values(hop.RelationIDs))
			case "", "relation":
				if !configIdentifier.MatchString(hop.RelationID) || (hop.Direction != rollupForward && hop.Direction != rollupReverse) ||
					hop.TypeID != "" || hop.RelationIDs != nil {
					return invalid("invalid_project_rollup_path", "关联路径须指定关系和正向或反向")
				}
				hop.Kind = ""
			default:
				return invalid("invalid_project_rollup_path", "路径只支持关系、子任务和后代")
			}
		}
	}
	return nil
}

func rollupTerminalTypes(rollup ProjectRollup, types map[string]ProjectWorkItemType, relations map[string]Relation) (map[string]bool, error) {
	if types[rollup.SourceTypeID].ID == "" {
		return nil, invalid("invalid_project_rollup_path", "汇总起始工作项类型不存在")
	}
	current := map[string]bool{rollup.SourceTypeID: true}
	for _, hop := range rollup.Path {
		switch hop.Kind {
		case rollupChildrenHop:
			if !types[hop.TypeID].IsTask {
				return nil, invalid("invalid_project_rollup_path", "子任务路径的目标须为已定义的子任务类型")
			}
			current = map[string]bool{hop.TypeID: true}
		case rollupDescendantsHop:
			var err error
			current, err = rollupDescendantTypes(current, hop.RelationIDs, types, relations)
			if err != nil {
				return nil, err
			}
		default:
			relation := relations[hop.RelationID]
			from, to := relation.SourceTypeID, relation.TargetTypeID
			if hop.Direction == rollupReverse {
				from, to = to, from
			}
			if relation.ID == "" || !current[from] || types[to].ID == "" {
				return nil, invalid("invalid_project_rollup_path", "汇总路径须使用已定义的关系，且前后类型连续")
			}
			current = map[string]bool{to: true}
		}
	}
	return current, nil
}

func rollupDescendantTypes(start map[string]bool, relationIDs []string, types map[string]ProjectWorkItemType, relations map[string]Relation) (map[string]bool, error) {
	bySource := make(map[string][]Relation)
	for _, id := range relationIDs {
		relation := relations[id]
		source, target := types[relation.SourceTypeID], types[relation.TargetTypeID]
		if relation.ID == "" || !relation.Hierarchy || source.ID == "" || source.Disabled || target.ID == "" || target.Disabled {
			return nil, invalid("invalid_project_rollup_path", "后代路径只能引用连接已启用工作项类型的层级关系")
		}
		bySource[source.ID] = append(bySource[source.ID], relation)
	}

	// A start type is a possible result only when a selected relation reaches it.
	// Expanding each reached type at its shortest distance is sufficient even when types form cycles.
	terminal := make(map[string]bool)
	reachedRelations := make(map[string]bool)
	frontier := start
	for depth := 0; depth < maxRecordHierarchyDepth && len(frontier) != 0; depth++ {
		next := make(map[string]bool)
		for source := range frontier {
			for _, relation := range bySource[source] {
				reachedRelations[relation.ID] = true
				target := relation.TargetTypeID
				if !terminal[target] {
					terminal[target] = true
					next[target] = true
				}
			}
		}
		frontier = next
	}
	if len(terminal) == 0 || len(reachedRelations) != len(relationIDs) {
		return nil, invalid("invalid_project_rollup_path", "后代路径的全部关系须能从前一跳在 10 层深度内到达")
	}
	return terminal, nil
}

func validateProjectRollup(rollup ProjectRollup, types map[string]ProjectWorkItemType, fields map[string]ProjectField,
	bindings map[string]map[string]bool, relations map[string]Relation) error {
	terminals, err := rollupTerminalTypes(rollup, types, relations)
	if err != nil || rollup.Operation != rollupSum {
		return err
	}
	for terminal := range terminals {
		if !bindings[terminal][rollup.FieldID] || fields[rollup.FieldID].Kind != "number" {
			return invalid("invalid_project_rollup_field", "求和字段须为路径每个终点类型绑定的数字字段")
		}
	}
	return nil
}

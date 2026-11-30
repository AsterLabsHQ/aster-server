package store

import "strings"

type ProjectRollup struct {
	ID           string             `json:"id"`
	Name         string             `json:"name"`
	SourceTypeID string             `json:"sourceTypeId"`
	Path         []ProjectRollupHop `json:"path"`
	Operation    string             `json:"operation"`
	FieldID      string             `json:"fieldId,omitempty"`
}

type ProjectRollupHop struct {
	Kind       string `json:"kind,omitempty"`
	RelationID string `json:"relationId,omitempty"`
	Direction  string `json:"direction,omitempty"`
	TypeID     string `json:"typeId,omitempty"`
}

const (
	rollupCount          = "count"
	rollupSum            = "sum"
	rollupStatusCount    = "status_counts"
	rollupChildrenHop    = "children"
	rollupForward        = "forward"
	rollupReverse        = "reverse"
	maxProjectRollups    = 40
	maxProjectRollupHops = 4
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
				if !configIdentifier.MatchString(hop.TypeID) || hop.RelationID != "" || hop.Direction != "" {
					return invalid("invalid_project_rollup_path", "子任务路径只可指定子任务类型")
				}
			case "", "relation":
				if !configIdentifier.MatchString(hop.RelationID) || (hop.Direction != rollupForward && hop.Direction != rollupReverse) || hop.TypeID != "" {
					return invalid("invalid_project_rollup_path", "关联路径须指定关系和正向或反向")
				}
				hop.Kind = ""
			default:
				return invalid("invalid_project_rollup_path", "路径只支持关系和子任务")
			}
		}
	}
	return nil
}

func rollupTerminalType(rollup ProjectRollup, types map[string]ProjectWorkItemType, relations map[string]Relation) (string, error) {
	current := rollup.SourceTypeID
	if types[current].ID == "" {
		return "", invalid("invalid_project_rollup_path", "汇总起始工作项类型不存在")
	}
	for _, hop := range rollup.Path {
		if hop.Kind == rollupChildrenHop {
			if !types[hop.TypeID].IsTask {
				return "", invalid("invalid_project_rollup_path", "子任务路径的目标须为已定义的子任务类型")
			}
			current = hop.TypeID
			continue
		}
		relation := relations[hop.RelationID]
		from, to := relation.SourceTypeID, relation.TargetTypeID
		if hop.Direction == rollupReverse {
			from, to = to, from
		}
		if relation.ID == "" || from != current || types[to].ID == "" {
			return "", invalid("invalid_project_rollup_path", "汇总路径须使用已定义的关系，且前后类型连续")
		}
		current = to
	}
	return current, nil
}

func validateProjectRollup(rollup ProjectRollup, types map[string]ProjectWorkItemType, fields map[string]ProjectField,
	bindings map[string]map[string]bool, relations map[string]Relation) error {
	terminal, err := rollupTerminalType(rollup, types, relations)
	if err != nil {
		return err
	}
	if rollup.Operation == rollupSum && (!bindings[terminal][rollup.FieldID] || fields[rollup.FieldID].Kind != "number") {
		return invalid("invalid_project_rollup_field", "求和字段须为路径终点类型绑定的数字字段")
	}
	return nil
}

package store

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
)

const projectViewModeTree = "tree"

type ProjectTreeViewSettings struct {
	TreeID             string                 `json:"treeId"`
	Depth              int                    `json:"depth"`
	RootSort           string                 `json:"rootSort,omitempty"`
	Levels             []ProjectTreeViewLevel `json:"levels,omitempty"`
	HideEmptyAncestors bool                   `json:"hideEmptyAncestors,omitempty"`
}

type ProjectTreeViewLevel struct {
	Level       int                `json:"level"`
	Filter      *RecordQueryFilter `json:"filter,omitempty"`
	Sort        string             `json:"sort,omitempty"`
	FormulaSort *RecordFormulaSort `json:"formulaSort,omitempty"`
	Columns     *[]string          `json:"columns,omitempty"`
}

type storedProjectViewSettings struct {
	ViewInput
	TreeBinding string `json:"treeBinding,omitempty"`
}

func marshalProjectViewSettings(input ViewInput, treeBinding string) ([]byte, error) {
	return json.Marshal(storedProjectViewSettings{ViewInput: input, TreeBinding: treeBinding})
}

func bindProjectTreeView(definition *ProjectDefinition, input ViewInput) (string, error) {
	if input.Mode != projectViewModeTree {
		return "", nil
	}
	_, binding, err := projectTreeViewDefinition(definition, input)
	return binding, err
}

func (settings ProjectTreeViewSettings) level(number int) ProjectTreeViewLevel {
	for _, level := range settings.Levels {
		if level.Level == number {
			return level
		}
	}
	return ProjectTreeViewLevel{Level: number}
}

func normalizeProjectTreeViewSettings(settings *ProjectTreeViewSettings, rootFormulaSort *RecordFormulaSort) (*ProjectTreeViewSettings, error) {
	if settings == nil {
		return nil, nil
	}
	if !configIdentifier.MatchString(settings.TreeID) || settings.Depth < 1 || settings.Depth > maxProjectHierarchyTreeLevels+1 {
		return nil, invalid("invalid_tree_view_settings", "树形视图须选择层级树并显示 1 至 10 层")
	}
	if !validProjectTreeViewSort(settings.RootSort, rootFormulaSort) {
		return nil, invalid("invalid_tree_view_sort", "根层的常规排序和公式排序只能选择一种")
	}
	if len(settings.Levels) > settings.Depth-1 {
		return nil, invalid("invalid_tree_view_level", "子层设置必须位于已选择的显示层级内")
	}
	result := *settings
	result.Levels = slices.Clone(settings.Levels)
	seen := make(map[int]bool, len(result.Levels))
	for i := range result.Levels {
		level := &result.Levels[i]
		if level.Level < 2 || level.Level > settings.Depth || seen[level.Level] {
			return nil, invalid("invalid_tree_view_level", "子层设置必须引用不重复的已显示子层")
		}
		seen[level.Level] = true
		if !validProjectTreeViewSort(level.Sort, level.FormulaSort) {
			return nil, invalid("invalid_tree_view_sort", "子层的常规排序和公式排序只能选择一种")
		}
		if err := normalizeRecordFormulaSort(level.FormulaSort); err != nil {
			return nil, err
		}
		var err error
		level.Filter, err = normalizeRecordQueryFilter(level.Filter)
		if err != nil {
			return nil, err
		}
		level.Columns, err = normalizeProjectViewColumns(level.Columns)
		if err != nil {
			return nil, err
		}
	}
	slices.SortFunc(result.Levels, func(left, right ProjectTreeViewLevel) int { return cmp.Compare(left.Level, right.Level) })
	return &result, nil
}

func validProjectTreeViewSort(sort string, formulaSort *RecordFormulaSort) bool {
	switch sort {
	case "":
		return true
	case recordQueryCreatedDesc, recordQueryCreatedAsc, recordQueryTitleAsc, recordQueryTitleDesc:
		return formulaSort == nil
	default:
		return false
	}
}

// The binding covers only the selected prefix. Renaming the tree or changing
// layers that this view never displays preserves its binding.
func projectTreeViewDefinition(definition *ProjectDefinition, input ViewInput) (ProjectHierarchyTree, string, error) {
	settings := input.Tree
	if definition == nil || settings == nil || input.Scope == viewScopeFixed || settings.Depth < 1 {
		return ProjectHierarchyTree{}, "", invalid("invalid_tree_view_reference", "树形视图须使用条件范围并选择有效的层级树")
	}
	index := slices.IndexFunc(definition.HierarchyTrees, func(tree ProjectHierarchyTree) bool { return tree.ID == settings.TreeID })
	if index < 0 {
		return ProjectHierarchyTree{}, "", invalid("invalid_tree_view_reference", "所选层级树不存在")
	}
	tree := definition.HierarchyTrees[index]
	if tree.RootTypeID != input.TypeID || settings.Depth-1 > len(tree.Levels) {
		return ProjectHierarchyTree{}, "", invalid("invalid_tree_view_reference", "所选层级树须与视图根类型和显示深度相符")
	}
	tree.Levels = tree.Levels[:settings.Depth-1]
	encoded, err := json.Marshal(struct {
		ID, RootTypeID string
		Levels         []ProjectHierarchyTreeLevel
	}{tree.ID, tree.RootTypeID, sliceOrEmpty(tree.Levels)})
	if err != nil {
		return ProjectHierarchyTree{}, "", err
	}
	return tree, recordQueryChecksum(encoded), nil
}

func resolveProjectTreeView(definition *ProjectDefinition, view SavedView) (ProjectHierarchyTree, error) {
	tree, binding, err := projectTreeViewDefinition(definition, view.ViewInput)
	if err != nil || binding != view.treeBinding {
		return ProjectHierarchyTree{}, conflict("stale_tree_view", "视图使用的层级结构已变化，请重新配置")
	}
	return tree, nil
}

func isStaleProjectTreeView(err error) bool {
	var failure *Error
	return errors.As(err, &failure) && failure.Code == "stale_tree_view"
}

func projectTreeLevelType(tree ProjectHierarchyTree, number int) string {
	if number == 1 {
		return tree.RootTypeID
	}
	if number < 2 || number-2 >= len(tree.Levels) {
		return ""
	}
	return tree.Levels[number-2].TypeID
}

func rewriteProjectTreeViewSettings(settings *ProjectTreeViewSettings, rewrite func(kind, id string) string) *ProjectTreeViewSettings {
	if settings == nil {
		return nil
	}
	result := *settings
	if rewrite == nil {
		rewrite = func(_, id string) string { return id }
	}
	result.TreeID = rewrite(projectDefinitionHierarchyTree, result.TreeID)
	result.Levels = slices.Clone(settings.Levels)
	rewriteField := func(id string) string { return rewrite(projectDefinitionField, id) }
	for i := range result.Levels {
		level := &result.Levels[i]
		level.Filter = cloneRecordFilter(level.Filter, rewriteField)
		if level.FormulaSort != nil {
			sort := *level.FormulaSort
			sort.FieldID = rewriteField(sort.FieldID)
			level.FormulaSort = &sort
		}
		if level.Columns != nil {
			columns := slices.Clone(*level.Columns)
			for j, field := range columns {
				if !projectViewSystemColumn(field) {
					columns[j] = rewriteField(field)
				}
			}
			level.Columns = &columns
		}
	}
	return &result
}

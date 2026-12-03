package store

import (
	"strconv"
	"strings"
)

type ProjectHierarchyTree struct {
	ID         string                      `json:"id"`
	Name       string                      `json:"name"`
	RootTypeID string                      `json:"rootTypeId"`
	Levels     []ProjectHierarchyTreeLevel `json:"levels"`
}

type ProjectHierarchyTreeLevel struct {
	Kind       string `json:"kind"`
	TypeID     string `json:"typeId"`
	RelationID string `json:"relationId,omitempty"`
}

const (
	projectHierarchyTreeLevelHierarchy = "hierarchy"
	projectHierarchyTreeLevelTask      = "task"
	maxProjectHierarchyTrees           = 10
	maxProjectHierarchyTreeLevels      = maxRecordHierarchyDepth - 1 // The root also occupies one display level.
)

func normalizeProjectHierarchyTrees(trees []ProjectHierarchyTree) error {
	if len(trees) > maxProjectHierarchyTrees {
		return invalid("invalid_project_hierarchy_tree", "每个项目最多设置 10 棵层级树")
	}
	seen := make(map[string]bool, len(trees))
	for i := range trees {
		tree := &trees[i]
		tree.Name = strings.TrimSpace(tree.Name)
		tree.Levels = sliceOrEmpty(tree.Levels)
		if !configIdentifier.MatchString(tree.ID) || seen[tree.ID] || !configText(tree.Name, 120) ||
			!configIdentifier.MatchString(tree.RootTypeID) {
			return invalid("invalid_project_hierarchy_tree", "层级树须提供有效的唯一标识、名称和根类型")
		}
		if len(tree.Levels) > maxProjectHierarchyTreeLevels {
			return invalid("invalid_project_hierarchy_tree", "层级树包含根项在内最多显示 10 层")
		}
		seen[tree.ID] = true
		for index, level := range tree.Levels {
			if err := validateProjectHierarchyTreeLevelShape(level, index == len(tree.Levels)-1); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateProjectHierarchyTreeLevelShape(level ProjectHierarchyTreeLevel, last bool) error {
	if !configIdentifier.MatchString(level.TypeID) {
		return invalid("invalid_project_hierarchy_tree_level", "层级树的每一层须指定有效的工作项类型")
	}
	switch level.Kind {
	case projectHierarchyTreeLevelHierarchy:
		if !configIdentifier.MatchString(level.RelationID) {
			return invalid("invalid_project_hierarchy_tree_level", "层级关系层须指定有效的关系")
		}
	case projectHierarchyTreeLevelTask:
		if !last || level.RelationID != "" {
			return invalid("invalid_project_hierarchy_tree_level", "任务层只能作为最后一层，且不能指定关系")
		}
	default:
		return invalid("invalid_project_hierarchy_tree_level", "层级树的下一层须为层级关系或任务")
	}
	return nil
}

func visitProjectHierarchyTreeIssues(trees []ProjectHierarchyTree, types map[string]ProjectWorkItemType, relations map[string]Relation,
	visit projectPublicationIssueVisitor,
) bool {
	for _, tree := range trees {
		location := TemplatePublicationLocation{Section: "hierarchyTrees", ID: tree.ID, Name: tree.Name}
		root := types[tree.RootTypeID]
		if root.ID == "" || root.Disabled {
			rootLocation := location
			rootLocation.WorkItemTypeID, rootLocation.WorkItemTypeName = tree.RootTypeID, root.Name
			if visit(invalid("invalid_project_hierarchy_tree_root", "层级树的根须引用已启用的工作项类型"), rootLocation) {
				return true
			}
		}
		previousTypeID := tree.RootTypeID
		for index, level := range tree.Levels {
			kind := types[level.TypeID]
			relation := relations[level.RelationID]
			err := validateProjectHierarchyTreeLevel(level, index == len(tree.Levels)-1, previousTypeID, kind, relation)
			if err != nil {
				position := strconv.Itoa(index + 2)
				levelLocation := projectPublicationItem(location, "level-"+position, "第 "+position+" 层")
				levelLocation.WorkItemTypeID, levelLocation.WorkItemTypeName = level.TypeID, kind.Name
				if visit(err, levelLocation) {
					return true
				}
			}
			previousTypeID = level.TypeID
		}
	}
	return false
}

func validateProjectHierarchyTreeLevel(level ProjectHierarchyTreeLevel, last bool, previousTypeID string, kind ProjectWorkItemType, relation Relation) error {
	if err := validateProjectHierarchyTreeLevelShape(level, last); err != nil {
		return err
	}
	if kind.ID == "" || kind.Disabled {
		return invalid("invalid_project_hierarchy_tree_level", "层级树的每一层须引用已启用的工作项类型")
	}
	if level.Kind == projectHierarchyTreeLevelTask {
		if !kind.IsTask {
			return invalid("invalid_project_hierarchy_tree_level", "任务层须引用已启用的任务类型")
		}
		return nil
	}
	if relation.ID == "" || !relation.Hierarchy || relation.SourceTypeID != previousTypeID || relation.TargetTypeID != level.TypeID {
		return invalid("invalid_project_hierarchy_tree_level", "每层的层级关系须存在，且来源和目标类型须分别与上一层和本层一致")
	}
	return nil
}

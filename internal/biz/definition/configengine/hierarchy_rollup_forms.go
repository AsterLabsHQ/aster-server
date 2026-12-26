package configengine

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const (
	MaxRecordHierarchyDepth            = 10
	ProjectHierarchyTreeLevelHierarchy = "hierarchy"
	ProjectHierarchyTreeLevelTask      = "task"
	MaxProjectHierarchyTrees           = 10
	MaxProjectHierarchyTreeLevels      = MaxRecordHierarchyDepth - 1

	RollupCount          = "count"
	RollupSum            = "sum"
	RollupStatusCount    = "status_counts"
	RollupChildrenHop    = "children"
	RollupDescendantsHop = "descendants"
	RollupForward        = "forward"
	RollupReverse        = "reverse"
	MaxProjectRollups    = 40
	MaxProjectRollupHops = 4
	MaxRollupRelations   = 150

	MaxCrossSpaceFieldsPerType = crossspacemodel.MaxFieldsPerType
	CrossSpaceFieldCreate      = "create"
	CrossSpaceFieldDetail      = "detail"
)

func NormalizeRecordHierarchyRelation(relation *Relation) error {
	if !relation.Hierarchy {
		return nil
	}
	if relation.SourceMax != nil || (relation.TargetMax != nil && *relation.TargetMax != 1) ||
		relation.TargetFieldID != "" || relation.TargetOptionID != "" {
		return invalid("invalid_record_hierarchy_relation", "层级关系只允许一个父项，子项数量不限，且不能设置目标字段或选项限制")
	}
	one := 1
	relation.TargetMax = &one
	return nil
}

func NormalizeProjectHierarchyTrees(trees []ProjectHierarchyTree) error {
	if len(trees) > MaxProjectHierarchyTrees {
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
		if len(tree.Levels) > MaxProjectHierarchyTreeLevels {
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
	case ProjectHierarchyTreeLevelHierarchy:
		if !configIdentifier.MatchString(level.RelationID) {
			return invalid("invalid_project_hierarchy_tree_level", "层级关系层须指定有效的关系")
		}
	case ProjectHierarchyTreeLevelTask:
		if !last || level.RelationID != "" {
			return invalid("invalid_project_hierarchy_tree_level", "任务层只能作为最后一层，且不能指定关系")
		}
	default:
		return invalid("invalid_project_hierarchy_tree_level", "层级树的下一层须为层级关系或任务")
	}
	return nil
}

func VisitProjectHierarchyTreeIssues(trees []ProjectHierarchyTree, types map[string]ProjectWorkItemType, relations map[string]Relation,
	visit ProjectPublicationIssueVisitor,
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
	if level.Kind == ProjectHierarchyTreeLevelTask {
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

func NormalizeProjectRollups(rollups []ProjectRollup) error {
	if len(rollups) > MaxProjectRollups {
		return invalid("invalid_project_rollup", "一个空间最多设置 40 个关联汇总")
	}
	seen := make(map[string]bool, len(rollups))
	for i := range rollups {
		rollup := &rollups[i]
		rollup.Name = strings.TrimSpace(rollup.Name)
		if !configIdentifier.MatchString(rollup.ID) || seen[rollup.ID] || !configText(rollup.Name, 120) ||
			!configIdentifier.MatchString(rollup.SourceTypeID) || len(rollup.Path) < 1 || len(rollup.Path) > MaxProjectRollupHops {
			return invalid("invalid_project_rollup", "关联汇总须有有效且唯一的标识、名称、起始类型和 1 至 4 跳的路径")
		}
		seen[rollup.ID] = true
		switch rollup.Operation {
		case RollupCount, RollupStatusCount:
			if rollup.FieldID != "" {
				return invalid("invalid_project_rollup_field", "记录计数和状态分类计数无需指定字段")
			}
		case RollupSum:
			if !configIdentifier.MatchString(rollup.FieldID) {
				return invalid("invalid_project_rollup_field", "数值求和须指定有效的字段标识")
			}
		default:
			return invalid("invalid_project_rollup", "汇总方式须为计数、数值求和或状态分类计数")
		}
		for j := range rollup.Path {
			hop := &rollup.Path[j]
			switch hop.Kind {
			case RollupChildrenHop:
				if !configIdentifier.MatchString(hop.TypeID) || hop.RelationID != "" || hop.RelationIDs != nil || hop.Direction != "" {
					return invalid("invalid_project_rollup_path", "子任务路径只可指定子任务类型")
				}
			case RollupDescendantsHop:
				if hop.RelationID != "" || hop.Direction != "" || hop.TypeID != "" ||
					len(hop.RelationIDs) == 0 || !validDefinitionIDs(hop.RelationIDs, MaxRollupRelations) {
					return invalid("invalid_project_rollup_path", "后代路径须指定 1 至 150 个不重复的层级关系")
				}
				hop.RelationIDs = slices.Sorted(slices.Values(hop.RelationIDs))
			case "", "relation":
				if !configIdentifier.MatchString(hop.RelationID) || (hop.Direction != RollupForward && hop.Direction != RollupReverse) ||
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

func RollupTerminalTypes(rollup ProjectRollup, types map[string]ProjectWorkItemType, relations map[string]Relation) (map[string]bool, error) {
	if types[rollup.SourceTypeID].ID == "" {
		return nil, invalid("invalid_project_rollup_path", "汇总起始工作项类型不存在")
	}
	current := map[string]bool{rollup.SourceTypeID: true}
	for _, hop := range rollup.Path {
		switch hop.Kind {
		case RollupChildrenHop:
			if !types[hop.TypeID].IsTask {
				return nil, invalid("invalid_project_rollup_path", "子任务路径的目标须为已定义的子任务类型")
			}
			current = map[string]bool{hop.TypeID: true}
		case RollupDescendantsHop:
			var err error
			current, err = rollupDescendantTypes(current, hop.RelationIDs, types, relations)
			if err != nil {
				return nil, err
			}
		default:
			relation := relations[hop.RelationID]
			from, to := relation.SourceTypeID, relation.TargetTypeID
			if hop.Direction == RollupReverse {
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
	terminal := make(map[string]bool)
	reachedRelations := make(map[string]bool)
	frontier := start
	for depth := 0; depth < MaxRecordHierarchyDepth && len(frontier) != 0; depth++ {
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

func ValidateProjectRollup(rollup ProjectRollup, types map[string]ProjectWorkItemType, fields map[string]ProjectField,
	bindings map[string]map[string]bool, relations map[string]Relation) error {
	terminals, err := RollupTerminalTypes(rollup, types, relations)
	if err != nil || rollup.Operation != RollupSum {
		return err
	}
	for terminal := range terminals {
		if !bindings[terminal][rollup.FieldID] || fields[rollup.FieldID].Kind != "number" {
			return invalid("invalid_project_rollup_field", "求和字段须为路径每个终点类型绑定的数字字段")
		}
	}
	return nil
}

func NormalizeProjectCrossSpaceFields(fields []ProjectCrossSpaceFieldDefinition) error {
	if len(fields) > MaxCrossSpaceFieldsPerType {
		return invalid("cross_space_field_limit", "每个工作项类型最多配置 40 个跨空间关联字段")
	}
	ids := make(map[string]bool, len(fields))
	for i := range fields {
		field := &fields[i]
		field.Name = strings.TrimSpace(field.Name)
		if !configIdentifier.MatchString(field.ID) || ids[field.ID] || !configText(field.Name, 120) ||
			!validDefinitionIDs(field.Contexts, 2) || len(field.Contexts) == 0 || !validDefinitionIDs(field.WorkflowIDs, 80) ||
			slices.ContainsFunc(field.Contexts, func(context string) bool { return context != CrossSpaceFieldCreate && context != CrossSpaceFieldDetail }) ||
			(field.RequiredOnCreate && !slices.Contains(field.Contexts, CrossSpaceFieldCreate)) {
			return invalid("invalid_cross_space_field", "跨空间字段须有唯一标识、名称及有效表单范围，创建必填须显示于创建表单")
		}
		ids[field.ID] = true
		slices.Sort(field.Contexts)
		slices.Sort(field.WorkflowIDs)
	}
	return nil
}

func RewriteProjectCrossSpaceFields(fields []ProjectCrossSpaceFieldDefinition, rewrite func(kind, id string) string) []ProjectCrossSpaceFieldDefinition {
	result := slices.Clone(fields)
	for i := range result {
		result[i].Contexts = slices.Clone(result[i].Contexts)
		result[i].WorkflowIDs = RewriteProjectImportReferences(result[i].WorkflowIDs, ProjectDefinitionWorkflow, rewrite)
		slices.Sort(result[i].WorkflowIDs)
	}
	return result
}

func HasRequiredCrossSpaceField(kind ProjectWorkItemType, workflowID string) bool {
	return slices.ContainsFunc(kind.CrossSpaceFields, func(field ProjectCrossSpaceFieldDefinition) bool {
		return field.RequiredOnCreate && field.Applies("create", workflowID)
	})
}

func NormalizeProjectTypeFormSelection(kind *ProjectWorkItemType) error {
	if (kind.CreateFormID != "" && !configIdentifier.MatchString(kind.CreateFormID)) ||
		(kind.DetailFormID != "" && !configIdentifier.MatchString(kind.DetailFormID)) || len(kind.DetailFormVariants) > 80 {
		return invalid("invalid_project_form_selector", "创建或详情表单标识无效，或详情表单方案超出上限")
	}
	if len(kind.DetailFormVariants) == 0 {
		kind.DetailFormVariants = nil
		return nil
	}
	seen := make(map[string]bool, len(kind.DetailFormVariants))
	for i := range kind.DetailFormVariants {
		variant := &kind.DetailFormVariants[i]
		if !configIdentifier.MatchString(variant.FormID) || !validDefinitionIDs(variant.RoleIDs, 80) ||
			(variant.BusinessLineKey == "" && len(variant.RoleIDs) == 0) ||
			(variant.BusinessLineKey != "" && !configIdentifier.MatchString(variant.BusinessLineKey)) {
			return invalid("invalid_project_form_selector", "详情表单方案须指定详情表单和有效的角色或业务线路由键")
		}
		variant.RoleIDs = slices.Sorted(slices.Values(variant.RoleIDs))
		selector := variant.BusinessLineKey + "\x00" + strings.Join(variant.RoleIDs, "\x00")
		if seen[selector] {
			return invalid("invalid_project_form_selector", "详情表单方案的角色与业务线条件不可重复")
		}
		seen[selector] = true
	}
	return nil
}

func NormalizeProjectFormOptions(form *ProjectForm) error {
	if err := normalizeProjectDetailLayout(form); err != nil {
		return err
	}
	if (form.Context != "create" && len(form.RequiredRoleIDs) > 0) || !validDefinitionIDs(form.RequiredRoleIDs, 80) {
		return invalid("invalid_project_form_roles", "只有创建表单可要求分配有效且不重复的角色")
	}
	form.RequiredRoleIDs = slices.Sorted(slices.Values(form.RequiredRoleIDs))
	for i := range form.Fields {
		item := &form.Fields[i]
		for _, slot := range projectFormConditionSlots(item) {
			if *slot == nil {
				continue
			}
			if form.Context == "transition" || (*slot).FieldID == item.FieldID {
				return invalid("invalid_project_form_condition", "仅创建和详情表单支持字段条件，且须引用另一个字段")
			}
			// Independent rules may reference the same controller.
			conditions := []ProjectFormCondition{**slot}
			if err := NormalizeRuleFieldConditions(conditions, "invalid_project_form_condition", "表单条件须使用有效的单选选项标识"); err != nil {
				return err
			}
			*slot = &conditions[0]
		}
	}
	return nil
}

func projectFormConditionSlots(field *ProjectFormField) [3]**ProjectFormCondition {
	return [3]**ProjectFormCondition{&field.RequiredWhen, &field.VisibleWhen, &field.ReadOnlyWhen}
}

func projectFormConditionCycle(fields []ProjectFormField) string {
	// A required field that waits for another one blocks nobody, so only rules that close a field count.
	pending := indexBy(fields, func(field ProjectFormField) string { return field.FieldID })
	visiting := make(map[string]bool, len(fields))
	var visit func(string) string
	visit = func(id string) string {
		if visiting[id] {
			return id
		}
		field, ok := pending[id]
		if !ok {
			return ""
		}
		delete(pending, id)
		visiting[id] = true
		for _, condition := range []*ProjectFormCondition{field.VisibleWhen, field.ReadOnlyWhen} {
			if condition == nil {
				continue
			}
			if cycle := visit(condition.FieldID); cycle != "" {
				return cycle
			}
		}
		delete(visiting, id)
		return ""
	}
	for _, field := range fields {
		if cycle := visit(field.FieldID); cycle != "" {
			return cycle
		}
	}
	return ""
}

func CloneProjectDetailLayout(layout *ProjectDetailLayout) *ProjectDetailLayout {
	if layout == nil {
		return nil
	}
	result := ProjectDetailLayout{Tabs: slices.Clone(layout.Tabs)}
	for i := range result.Tabs {
		tab := &result.Tabs[i]
		tab.Groups = slices.Clone(tab.Groups)
		for j := range tab.Groups {
			tab.Groups[j].FieldIDs = slices.Clone(tab.Groups[j].FieldIDs)
		}
		tab.RelatedViews = slices.Clone(tab.RelatedViews)
		for j := range tab.RelatedViews {
			view := &tab.RelatedViews[j]
			view.NameTemplate = slices.Clone(view.NameTemplate)
			view.DefaultOperations = cloneRelatedViewDefaultOperations(view.DefaultOperations, nil)
			view.Tree = RewriteProjectTreeViewSettings(view.Tree, nil)
			if view.Collaborators != nil {
				collaborators := *view.Collaborators
				collaborators.RoleIDs = slices.Clone(collaborators.RoleIDs)
				view.Collaborators = &collaborators
			}
			view.Sources = slices.Clone(view.Sources)
			for k := range view.Sources {
				view.Sources[k].WorkflowIDs = slices.Clone(view.Sources[k].WorkflowIDs)
				view.Sources[k].Filter = CloneRecordFilter(view.Sources[k].Filter, nil)
				view.Sources[k].CrossSpaceFilter = crossspacemodel.CloneRelatedViewFilter(view.Sources[k].CrossSpaceFilter)
			}
			view.Columns = slices.Clone(view.Columns)
			for k := range view.Columns {
				view.Columns[k].Mappings = slices.Clone(view.Columns[k].Mappings)
			}
		}
	}
	return &result
}

func normalizeProjectDetailLayout(form *ProjectForm) error {
	if form.DetailLayout == nil {
		return nil
	}
	if tabCount := len(form.DetailLayout.Tabs); form.Context != "detail" || tabCount < 1 || tabCount > 12 {
		return invalid("invalid_project_detail_layout", "仅详情表单可配置布局，且须包含 1 至 12 个标签页")
	}
	layout := CloneProjectDetailLayout(form.DetailLayout)
	remaining := make(map[string]bool, len(form.Fields))
	for _, field := range form.Fields {
		remaining[field.FieldID] = true
	}
	tabIDs := make(map[string]bool, len(layout.Tabs))
	viewIDs := make(map[string]bool)
	for i := range layout.Tabs {
		tab := &layout.Tabs[i]
		tab.Name = strings.TrimSpace(tab.Name)
		if !configIdentifier.MatchString(tab.ID) || tabIDs[tab.ID] || !configText(tab.Name, 120) ||
			len(tab.Groups) > 24 || len(tab.Groups)+len(tab.RelatedViews) == 0 || len(tab.RelatedViews) > 8 {
			return invalid("invalid_project_detail_layout", "详情布局标签页须包含分组或关联视图，最多 24 个分组和 8 个关联视图")
		}
		tabIDs[tab.ID] = true
		tab.Groups = sliceOrEmpty(tab.Groups)
		for j := range tab.RelatedViews {
			view := &tab.RelatedViews[j]
			if err := NormalizeProjectRelatedView(view, viewIDs); err != nil {
				return err
			}
			viewIDs[view.ID] = true
		}
		groupIDs := make(map[string]bool, len(tab.Groups))
		for j := range tab.Groups {
			group := &tab.Groups[j]
			group.Name = strings.TrimSpace(group.Name)
			if !configIdentifier.MatchString(group.ID) || groupIDs[group.ID] || !configText(group.Name, 120) ||
				len(group.FieldIDs) < 1 || len(group.FieldIDs) > 80 {
				return invalid("invalid_project_detail_layout", "详情布局的分组标识或名称无效、标识重复，或字段数量不在 1 至 80 个之间")
			}
			groupIDs[group.ID] = true
			for _, fieldID := range group.FieldIDs {
				if !remaining[fieldID] {
					return invalidProjectDetailLayoutFields()
				}
				delete(remaining, fieldID)
			}
		}
	}
	if len(remaining) > 0 {
		return invalidProjectDetailLayoutFields()
	}
	form.DetailLayout = layout
	return nil
}

func invalidProjectDetailLayoutFields() error {
	return invalid("invalid_project_detail_layout", "详情布局中的字段须来自当前表单，且每个表单字段须放置一次")
}

func normalizeProjectConditionValue(raw json.RawMessage) (json.RawMessage, bool) {
	value, err := normalizeProjectDefault(raw)
	return value, err == nil && len(value) > 0 && (value[0] == 't' || value[0] == 'f' || value[0] == '"')
}

func ValidateProjectTypeFormSelection(kind ProjectWorkItemType, forms map[string]ProjectForm, roles map[string]bool) error {
	valid := func(formID, context string) bool {
		form := forms[formID]
		return form.TypeID == kind.ID && form.Context == context
	}
	if (kind.CreateFormID != "" && !valid(kind.CreateFormID, "create")) ||
		(kind.DetailFormID != "" && !valid(kind.DetailFormID, "detail")) {
		return invalid("invalid_project_form_selector", "创建和详情须选择此类型及对应场景的表单")
	}
	for _, variant := range kind.DetailFormVariants {
		if !valid(variant.FormID, "detail") {
			return invalid("invalid_project_form_selector", "详情表单方案须使用所属工作项类型的详情表单")
		}
		for _, roleID := range variant.RoleIDs {
			if !roles[roleID] {
				return invalid("invalid_project_form_roles", "详情表单方案的角色须绑定到所属工作项类型")
			}
		}
	}
	return nil
}

func ValidateProjectFormCondition(condition *ProjectFormCondition, fields map[string]ProjectField, bound, restricted map[string]bool) error {
	if condition == nil {
		return nil
	}
	field := fields[condition.FieldID]
	if !bound[field.ID] || restricted[field.ID] || (field.Kind != "boolean" && field.Kind != "select") ||
		validateRecordField(field.AsProjectField(true), condition.Equals) != nil {
		return invalid("invalid_project_form_condition", "表单条件须使用本类型公开可读的布尔字段或单选字段及有效选项")
	}
	return nil
}

func DefinitionRecordForm(config ProjectDefinition, formID string) *ProjectForm {
	if formID != "" {
		for i := range config.Forms {
			if config.Forms[i].ID == formID {
				return &config.Forms[i]
			}
		}
	}
	return nil
}

func ValidateCreateFormFields(config ProjectDefinition, kind ProjectWorkItemType, values map[string]json.RawMessage) error {
	return validateCreateFormFieldsWithInputs(config, kind, values, nil)
}

func validateCreateFormFieldsWithInputs(config ProjectDefinition, kind ProjectWorkItemType, values map[string]json.RawMessage, runtimeInputs []string) error {
	form := DefinitionRecordForm(config, kind.CreateFormID)
	if form == nil {
		return nil
	}
	fields := workitemmodel.ProjectTypeFields(config, kind)
	for _, field := range form.Fields {
		if !workitemmodel.RecordFormFieldVisible(field, values) && !slices.Contains(runtimeInputs, field.VisibleWhen.FieldID) {
			continue
		}
		canBecomeRequired := (field.RequiredWhen != nil && slices.Contains(runtimeInputs, field.RequiredWhen.FieldID)) ||
			(field.VisibleWhen != nil && fields[field.FieldID].Required && slices.Contains(runtimeInputs, field.VisibleWhen.FieldID))
		if (field.Required || canBecomeRequired || workitemmodel.ProjectFormConditionMatches(field.RequiredWhen, values)) &&
			!slices.Contains(runtimeInputs, field.FieldID) && !workitemmodel.RecordFormHasRequiredValue(fields[field.FieldID], values[field.FieldID]) {
			return invalid("create_form_required_field", "请填写创建表单的必填字段")
		}
	}
	return nil
}

func ValidateCreateFormRoles(config ProjectDefinition, kind ProjectWorkItemType, assignments map[string][]string, inactiveRoleIDs ...string) error {
	form := DefinitionRecordForm(config, kind.CreateFormID)
	if form != nil {
		for _, roleID := range form.RequiredRoleIDs {
			if !slices.Contains(inactiveRoleIDs, roleID) && len(assignments[roleID]) == 0 {
				return invalid("create_form_required_role", "请为创建表单的必填角色分配人员")
			}
		}
	}
	return nil
}

func ValidateTaskTemplateCreateForms(config ProjectDefinition, templates []TaskTemplate) error {
	types := indexBy(config.Types, func(kind ProjectWorkItemType) string { return kind.ID })
	workflows := indexBy(config.Workflows, func(workflow ProjectWorkflow) string { return workflow.ID })
	for _, template := range templates {
		parent := types[template.ParentTypeID]
		if _, err := configmodel.ValidateTaskTemplateOwnerNodes(template, parent, workflows); err != nil {
			return err
		}
		if _, err := configmodel.ValidateTaskTemplateNodeDependencies(template, parent, workflows); err != nil {
			return err
		}
		for _, entry := range template.Items {
			if err := ValidateTaskTemplateItemCreateForm(config, workflows, parent, template.ID, entry); err != nil {
				return err
			}
		}
	}
	return nil
}

func ValidateTaskTemplateItemCreateForm(config ProjectDefinition, workflows map[string]ProjectWorkflow, parent ProjectWorkItemType, templateID string, entry TaskTemplateItem) error {
	kind, err := workitemmodel.ConfiguredProjectType(config, entry.TypeID)
	if err != nil {
		return err
	}
	if entry.AssigneeRoleID != "" && !slices.Contains(parent.RoleIDs, entry.AssigneeRoleID) {
		return invalidTaskTemplateAssigneeRole()
	}
	if entry.WorkflowID != "" {
		workflow := workflows[entry.WorkflowID]
		if workflow.ID == "" || !slices.Contains(kind.WorkflowIDs, workflow.ID) {
			return invalidTaskTemplateWorkflow()
		}
	}
	values, err := workitemmodel.RecordDefaultsWithInputs(entry.Values, config, kind, entry.InputFieldIDs)
	if err == nil {
		err = validateCreateFormFieldsWithInputs(config, kind, values, entry.InputFieldIDs)
	}
	if err != nil {
		if errs.HasCode(err, "field_option_disabled") || errs.HasCode(err, "field_option_has_children") {
			return err
		}
		return invalid("task_template_create_form_incompatible", fmt.Sprintf("任务模板 %s 的子任务 %s 不符合创建字段要求", templateID, entry.ID))
	}
	if GeneratedRecordNeedsBusinessLine(kind.BusinessLineForm, values, entry.InputFieldIDs) {
		return invalid("task_template_business_line_required", fmt.Sprintf("任务模板 %s 的子任务 %s 须配置业务线默认规则", templateID, entry.ID))
	}
	if TaskTemplateRequiresCrossSpaceField(kind, entry, values) {
		return invalid("task_template_cross_space_field_required", fmt.Sprintf("任务模板 %s 的子任务 %s 有必填的跨空间关联字段，需要单独创建", templateID, entry.ID))
	}
	if len(entry.DependsOn) > 0 {
		workflowID := entry.WorkflowID
		if workflowID == "" {
			businessLineKey := GeneratedBusinessLineRoutingKey(kind)
			for _, rule := range kind.WorkflowSelectionRules {
				if (rule.BusinessLineKey == "" || rule.BusinessLineKey == businessLineKey) && slices.ContainsFunc(rule.Conditions, func(condition ProjectFormCondition) bool {
					return slices.Contains(entry.InputFieldIDs, condition.FieldID)
				}) {
					return nil
				}
			}
			workflowID = SelectRecordCreationWorkflowForBusinessLine(kind, "", values, businessLineKey)
		}
		if workflowID != "" {
			workflow := workflows[workflowID]
			return validateTaskTemplateInitialStatus(entry, workflow.Statuses, workflow.InitialStatusID)
		}
	}
	return nil
}

func TaskTemplateRequiresCrossSpaceField(kind ProjectWorkItemType, entry TaskTemplateItem, values map[string]json.RawMessage) bool {
	businessLineKey := GeneratedBusinessLineRoutingKey(kind)
	primary := SelectRecordCreationWorkflowForBusinessLine(kind, entry.WorkflowID, values, businessLineKey)
	if HasRequiredCrossSpaceField(kind, primary) {
		return true
	}
	if entry.WorkflowID != "" {
		return false
	}
	if !slices.ContainsFunc(kind.WorkflowSelectionRules, func(rule WorkflowSelectionRule) bool {
		return (rule.BusinessLineKey == "" || rule.BusinessLineKey == businessLineKey) && slices.ContainsFunc(rule.Conditions, func(condition ProjectFormCondition) bool {
			return slices.Contains(entry.InputFieldIDs, condition.FieldID)
		})
	}) {
		return false
	}
	if HasRequiredCrossSpaceField(kind, kind.DefaultWorkflowID) {
		return true
	}
	return slices.ContainsFunc(kind.WorkflowSelectionRules, func(rule WorkflowSelectionRule) bool {
		return (rule.BusinessLineKey == "" || rule.BusinessLineKey == businessLineKey) && HasRequiredCrossSpaceField(kind, rule.WorkflowID)
	})
}

package store

import (
	"encoding/json"
	"slices"
	"strings"
)

func normalizeProjectTypeFormSelection(kind *ProjectWorkItemType) error {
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
		// The order of variants sets precedence. The role set within a variant has no order.
		variant.RoleIDs = slices.Sorted(slices.Values(variant.RoleIDs))
		selector := variant.BusinessLineKey + "\x00" + strings.Join(variant.RoleIDs, "\x00")
		if seen[selector] {
			return invalid("invalid_project_form_selector", "详情表单方案的角色与业务线条件不可重复")
		}
		seen[selector] = true
	}
	return nil
}

func normalizeProjectFormOptions(form *ProjectForm) error {
	if err := normalizeProjectDetailLayout(form); err != nil {
		return err
	}
	if (form.Context != "create" && len(form.RequiredRoleIDs) > 0) || !validDefinitionIDs(form.RequiredRoleIDs, 80) {
		return invalid("invalid_project_form_roles", "只有创建表单可要求分配有效且不重复的角色")
	}
	form.RequiredRoleIDs = slices.Sorted(slices.Values(form.RequiredRoleIDs))
	for i := range form.Fields {
		item := &form.Fields[i]
		condition := item.RequiredWhen
		if condition == nil {
			continue
		}
		if form.Context == "transition" || !configIdentifier.MatchString(condition.FieldID) || condition.FieldID == item.FieldID {
			return invalid("invalid_project_form_condition", "创建和详情的条件必填须引用另一个字段")
		}
		value, ok := normalizeProjectConditionValue(condition.Equals)
		if !ok {
			return invalid("invalid_project_form_condition", "条件必填须使用布尔值或单选选项标识")
		}
		if value[0] == '"' {
			var optionID string
			if json.Unmarshal(value, &optionID) != nil || !configIdentifier.MatchString(optionID) {
				return invalid("invalid_project_form_condition", "条件必填须使用有效的单选选项标识")
			}
		}
		item.RequiredWhen = &ProjectFormCondition{FieldID: condition.FieldID, Equals: value}
	}
	return nil
}

func cloneProjectDetailLayout(layout *ProjectDetailLayout) *ProjectDetailLayout {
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
			view.Tree = rewriteProjectTreeViewSettings(view.Tree, nil)
			if view.Collaborators != nil {
				collaborators := *view.Collaborators
				collaborators.RoleIDs = slices.Clone(collaborators.RoleIDs)
				view.Collaborators = &collaborators
			}
			view.Sources = slices.Clone(view.Sources)
			for k := range view.Sources {
				view.Sources[k].WorkflowIDs = slices.Clone(view.Sources[k].WorkflowIDs)
				view.Sources[k].Filter = cloneRecordFilter(view.Sources[k].Filter, nil)
				view.Sources[k].CrossSpaceFilter = cloneCrossSpaceRelatedViewFilter(view.Sources[k].CrossSpaceFilter)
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
	layout := cloneProjectDetailLayout(form.DetailLayout)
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
			if err := normalizeProjectRelatedView(view, viewIDs); err != nil {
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

func validateProjectTypeFormSelection(kind ProjectWorkItemType, forms map[string]ProjectForm, roles map[string]bool) error {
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

func validateProjectFormCondition(condition *ProjectFormCondition, fields map[string]ProjectField, bound, restricted map[string]bool) error {
	if condition == nil {
		return nil
	}
	field := fields[condition.FieldID]
	if !bound[field.ID] || restricted[field.ID] || (field.Kind != "boolean" && field.Kind != "select") ||
		validateRecordFieldValue(field.AsProjectField(true), condition.Equals) != nil {
		return invalid("invalid_project_form_condition", "条件必填须使用本类型公开可读的布尔字段或单选字段及有效选项")
	}
	return nil
}

func projectFormConditionMatches(condition *ProjectFormCondition, values map[string]json.RawMessage) bool {
	return condition != nil && nodeConditionMatches(ProjectNodeCondition(*condition), values)
}

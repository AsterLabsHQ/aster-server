package configengine

import (
	"bytes"
	"slices"
	"strings"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func ValidateWorkItemActionPolicy(policy *WorkItemActionPolicy) error {
	if policy == nil {
		return nil
	}
	if rule := policy.Create; rule != nil && (rule.Creator || rule.Assignees || len(rule.RoleIDs) != 0) {
		return invalid("invalid_work_item_action_policy", "创建权限只能按项目编辑成员、权限组或应用身份配置")
	}
	for _, rule := range []*WorkItemActionRule{policy.Transition, policy.Archive, policy.Restore} {
		if rule != nil && rule.Applications {
			return invalid("invalid_work_item_action_policy", "流转、归档和恢复操作仅支持成员身份")
		}
	}
	for _, rule := range []*WorkItemActionRule{policy.Delete, policy.Recover} {
		if rule != nil && rule.Applications {
			return invalid("invalid_work_item_action_policy", "删除工作项和从回收站恢复工作项仅支持成员身份")
		}
	}
	if rule := policy.TeamWorkTime; rule != nil && rule.Applications {
		return invalid("invalid_work_item_action_policy", "团队工时汇总仅支持成员身份")
	}
	if rule := policy.TeamWorkload; rule != nil && rule.Applications {
		return invalid("invalid_work_item_action_policy", "团队工作量汇总仅支持成员身份")
	}
	for _, rule := range policy.Rules() {
		if rule == nil {
			continue
		}
		if !validDefinitionIDs(rule.RoleIDs, 80) {
			return invalid("invalid_work_item_action_policy", "操作权限角色须使用有效且不重复的标识，最多 80 个")
		}
		if !validDefinitionIDs(rule.GroupIDs, 80) {
			return invalid("invalid_work_item_action_policy", "操作权限组须使用有效且不重复的标识，最多 80 个")
		}
	}
	return nil
}

func VisitSpaceActionPolicyGroups(config ProjectDefinition, visit func(ProjectWorkItemType, []string)) {
	for _, kind := range config.Types {
		if kind.ActionPolicy == nil {
			continue
		}
		for _, rule := range kind.ActionPolicy.Rules() {
			if rule == nil {
				continue
			}
			visit(kind, rule.GroupIDs)
		}
	}
}

func InvalidSpaceActionPolicyGroupReferences() error {
	return invalid("invalid_work_item_action_policy", "操作权限组须为当前租户的全局组或当前空间的自定义组")
}

func ValidateWorkItemActionPolicyBindings(policy *WorkItemActionPolicy, boundRoles map[string]bool) error {
	if policy == nil {
		return nil
	}
	for _, rule := range policy.Rules() {
		if rule == nil {
			continue
		}
		for _, id := range rule.RoleIDs {
			if !boundRoles[id] {
				return invalid("invalid_work_item_action_policy", "操作权限角色须绑定到该工作项类型")
			}
		}
	}
	return nil
}

func VisitSpaceReadWriteGroupReferences(configuration ProjectDefinition, visit func(kind ProjectWorkItemType, itemID, itemName string, ids []string)) {
	for _, kind := range configuration.Types {
		visit(kind, "", "", kind.ReadGroupIDs)
		for _, rule := range kind.VisibilityRules {
			visit(kind, rule.ID, rule.Name, rule.GroupIDs)
		}
		for _, field := range kind.FieldBindings {
			visit(kind, field.FieldID, "", field.ReadGroupIDs)
			visit(kind, field.FieldID, "", field.WriteGroupIDs)
		}
	}
}

func InvalidSpaceReadWriteGroupReferences() error {
	return invalid("invalid_permission_group_references", "工作项与字段权限组须为当前租户的全局组或当前空间的自定义组")
}

func NormalizeWorkItemVisibilityRules(rules []WorkItemVisibilityRule, boundFields map[string]Field) error {
	if len(rules) > 20 {
		return invalidVisibilityRule("每种工作项类型最多可设 20 条可见性规则")
	}
	seen := make(map[string]bool, len(rules))
	for i := range rules {
		rule := &rules[i]
		rule.Name = strings.TrimSpace(rule.Name)
		if !configIdentifier.MatchString(rule.ID) || seen[rule.ID] || !configText(rule.Name, 120) {
			return invalidVisibilityRule("可见性规则须提供唯一的标识和有效名称")
		}
		seen[rule.ID] = true
		switch rule.Match {
		case "always":
			if len(rule.Conditions) != 0 {
				return invalidVisibilityRule("始终生效的可见性规则不能设置条件")
			}
			rule.Conditions = sliceOrEmpty(rule.Conditions)
		case "all", "any":
			if len(rule.Conditions) == 0 || len(rule.Conditions) > 12 {
				return invalidVisibilityRule("每条有条件的可见性规则须设置 1 至 12 个条件")
			}
		default:
			return invalidVisibilityRule("请选择匹配全部条件、任一条件或始终生效")
		}
		groups, err := NormalizePermissionGroupIDs(rule.GroupIDs)
		if err != nil {
			return invalidVisibilityRule("可见性规则须使用有效且不重复的权限组标识，最多 80 个")
		}
		rule.GroupIDs = groups
		if !rule.Participants && len(groups) == 0 && len(rule.RelatedParticipants) == 0 && len(rule.ManagersOf) == 0 {
			return invalidVisibilityRule("可见性规则须指定参与人、权限组、关联工作项的参与资格或主管")
		}
		if err := normalizeRelatedParticipants(rule.RelatedParticipants); err != nil {
			return err
		}
		if err := validateWorkItemManagerAudience(rule.ManagersOf); err != nil {
			return err
		}
		for j := range rule.Conditions {
			condition := &rule.Conditions[j]
			if err := normalizeWorkItemVisibilityCondition(condition); err != nil {
				return err
			}
		}
	}
	if boundFields == nil {
		return nil
	}
	return ValidateWorkItemVisibilityRuleFields(rules, boundFields)
}

func normalizeRelatedParticipants(selectors []WorkItemRelatedParticipant) error {
	if len(selectors) > 12 {
		return invalidVisibilityRule("每条可见性规则最多设置 12 个关联参与资格")
	}
	seen := make(map[[2]string]bool, len(selectors))
	for i := range selectors {
		selector := &selectors[i]
		key := [2]string{selector.RelationID, selector.Direction}
		if !configIdentifier.MatchString(selector.RelationID) || (selector.Direction != "forward" && selector.Direction != "reverse") || seen[key] {
			return invalidVisibilityRule("关联参与资格须使用有效且不重复的关系和方向")
		}
		seen[key] = true
		if !validDefinitionIDs(selector.RoleIDs, 80) {
			return invalidVisibilityRule("关联工作项的流程角色须使用有效且不重复的标识，最多 80 个")
		}
		slices.Sort(selector.RoleIDs)
	}
	return nil
}

func validateWorkItemManagerAudience(selectors []WorkItemManagerAudience) error {
	if len(selectors) > 12 {
		return invalidVisibilityRule("每条可见性规则最多设置 12 个主管范围")
	}
	seen := make(map[WorkItemManagerAudience]bool, len(selectors))
	for _, selector := range selectors {
		if (selector.Scope != "direct" && selector.Scope != "chain") || seen[selector] {
			return invalidVisibilityRule("请选择有效且不重复的直属或逐级主管范围")
		}
		seen[selector] = true
		switch selector.Source {
		case "creator", "assignee":
			if selector.RoleID != "" {
				return invalidVisibilityRule("仅角色主管范围可设置流程角色")
			}
		case "role":
			if !configIdentifier.MatchString(selector.RoleID) {
				return invalidVisibilityRule("角色主管范围须设置有效的流程角色标识")
			}
		default:
			return invalidVisibilityRule("请选择创建人、负责人或指定流程角色的主管")
		}
	}
	return nil
}

func ValidateWorkItemVisibilityRuleReferences(kind ProjectWorkItemType, types map[string]ProjectWorkItemType, relations map[string]Relation) error {
	for _, rule := range kind.VisibilityRules {
		for _, selector := range rule.ManagersOf {
			if selector.Source == "role" && !slices.Contains(kind.RoleIDs, selector.RoleID) {
				return invalidVisibilityRule("主管范围引用的流程角色须绑定到当前工作项类型")
			}
		}
		for _, selector := range rule.RelatedParticipants {
			relation := relations[selector.RelationID]
			from, to := relation.SourceTypeID, relation.TargetTypeID
			if selector.Direction == "reverse" {
				from, to = to, from
			}
			linked := types[to]
			if relation.ID == "" || from != kind.ID || linked.ID == "" {
				return invalidVisibilityRule("关联参与资格须使用从当前工作项类型出发的有效关系方向")
			}
			for _, roleID := range selector.RoleIDs {
				if !slices.Contains(linked.RoleIDs, roleID) {
					return invalidVisibilityRule("关联参与资格的流程角色须绑定到关联工作项类型")
				}
			}
		}
	}
	return nil
}

func normalizeWorkItemVisibilityCondition(condition *WorkItemVisibilityCondition) error {
	if !configIdentifier.MatchString(condition.FieldID) {
		return invalidVisibilityRule("可见性条件须提供有效的字段标识")
	}
	switch condition.Operator {
	case "is_empty", "is_not_empty":
		if len(condition.Value) > 0 {
			return invalidVisibilityRule("为空和有值条件无需提供比较值")
		}
	case "equals", "not_equals":
		value, err := normalizeProjectDefault(condition.Value)
		if err != nil || value == nil {
			return invalidVisibilityRule("比较值须为有效的文本、数字或开关")
		}
		if bytes.Equal(value, []byte(`""`)) {
			return invalidVisibilityRule("请使用为空条件匹配空字符串")
		}
		condition.Value = bytes.Clone(value)
	default:
		return invalidVisibilityRule("请选择支持的可见性比较运算符")
	}
	return nil
}

func ValidateWorkItemVisibilityRuleFields(rules []WorkItemVisibilityRule, boundFields map[string]Field) error {
	for _, rule := range rules {
		for _, condition := range rule.Conditions {
			field := boundFields[condition.FieldID]
			switch field.Kind {
			case "text", "select", "boolean", "number", "percentage", "date":
			default:
				return invalidVisibilityRule("可见性条件须使用当前工作项绑定的文本、单选、开关、数字、百分比或日期字段")
			}
			if condition.Operator == "is_empty" || condition.Operator == "is_not_empty" {
				continue
			}
			field.Required = false
			option, err := workitemmodel.ValidateFieldValue(field, condition.Value)
			if err != nil {
				return invalidVisibilityRule("比较值须符合条件字段类型")
			}
			if field.Kind == "select" && !slices.ContainsFunc(field.Options, func(item Option) bool { return item.ID == option }) {
				return invalidVisibilityRule("比较值须为条件字段中存在的选项")
			}
		}
	}
	return nil
}

func invalidVisibilityRule(message string) error {
	return invalid("invalid_work_item_visibility_rule", message)
}

func CloneWorkItemVisibilityRules(rules []WorkItemVisibilityRule) []WorkItemVisibilityRule {
	rules = slices.Clone(rules)
	for i := range rules {
		rule := &rules[i]
		rule.GroupIDs = slices.Clone(rule.GroupIDs)
		rule.ManagersOf = slices.Clone(rule.ManagersOf)
		rule.RelatedParticipants = slices.Clone(rule.RelatedParticipants)
		for j := range rule.RelatedParticipants {
			rule.RelatedParticipants[j].RoleIDs = slices.Clone(rule.RelatedParticipants[j].RoleIDs)
		}
		rule.Conditions = slices.Clone(rule.Conditions)
		for j := range rule.Conditions {
			rule.Conditions[j].Value = bytes.Clone(rule.Conditions[j].Value)
		}
	}
	return rules
}

func CloneWorkItemOverallSchedule(value *WorkItemOverallSchedule) *WorkItemOverallSchedule {
	if value == nil {
		return nil
	}
	copied := *value
	copied.RoleIDs = slices.Clone(value.RoleIDs)
	return &copied
}

func validateWorkItemOverallSchedule(value *WorkItemOverallSchedule, isTask bool, fieldKind func(string) string, boundRole func(string) bool) error {
	if isTask {
		return invalid("invalid_work_item_overall_schedule", "子任务使用自身排期，不能绑定整体排期字段")
	}
	if !configIdentifier.MatchString(value.DateRangeFieldID) || fieldKind(value.DateRangeFieldID) != "date_range" ||
		!configIdentifier.MatchString(value.EstimateFieldID) || fieldKind(value.EstimateFieldID) != "number" {
		return invalid("invalid_work_item_overall_schedule", "整体排期须使用此工作项类型绑定的日期范围和数字字段")
	}
	if len(value.RoleIDs) == 0 || !validDefinitionIDs(value.RoleIDs, 80) ||
		slices.ContainsFunc(value.RoleIDs, func(id string) bool { return !boundRole(id) }) {
		return invalid("invalid_work_item_overall_schedule", "整体排期须使用 1 至 80 个不同且绑定到此工作项类型的角色")
	}
	return nil
}

func ValidateProjectDefinitionOverallSchedule(kind ProjectWorkItemType, fields map[string]ProjectField, roles map[string]ProjectRoleDefinition) error {
	if kind.OverallSchedule == nil {
		return nil
	}
	return validateWorkItemOverallSchedule(kind.OverallSchedule, kind.IsTask, func(id string) string {
		if !slices.ContainsFunc(kind.FieldBindings, func(binding ProjectFieldBinding) bool { return binding.FieldID == id }) {
			return ""
		}
		return fields[id].Kind
	}, func(id string) bool {
		_, defined := roles[id]
		return defined && slices.Contains(kind.RoleIDs, id)
	})
}

func ValidateProjectOverallSchedule(kind Type, definition *ProjectDefinition) error {
	if kind.OverallSchedule == nil {
		return nil
	}
	if definition == nil {
		return invalid("invalid_work_item_overall_schedule", "请通过工作项类型定义配置整体排期")
	}
	typeIndex := slices.IndexFunc(definition.Types, func(candidate ProjectWorkItemType) bool { return candidate.ID == kind.ID })
	if typeIndex < 0 {
		return invalid("invalid_work_item_overall_schedule", "整体排期须使用当前定义的工作项类型")
	}
	fields := indexBy(kind.Fields, func(field Field) string { return field.ID })
	roles := indexBy(definition.Roles, func(role ProjectRoleDefinition) string { return role.ID })
	return validateWorkItemOverallSchedule(kind.OverallSchedule, kind.IsTask || definition.Types[typeIndex].IsTask,
		func(id string) string { return fields[id].Kind },
		func(id string) bool {
			_, defined := roles[id]
			return defined && slices.Contains(definition.Types[typeIndex].RoleIDs, id)
		})
}

const MaxTerminationReasons = 30

func CloneTerminationReasons(reasons []TerminationReason) []TerminationReason {
	if len(reasons) == 0 {
		return nil
	}
	return slices.Clone(reasons)
}

func NormalizeTerminationReasons(reasons []TerminationReason) ([]TerminationReason, error) {
	if len(reasons) == 0 {
		return nil, nil
	}
	if len(reasons) > MaxTerminationReasons {
		return nil, invalid("invalid_termination_reasons", "终止原因最多可配置 30 项")
	}
	seen := make(map[string]bool, len(reasons))
	normalized := make([]TerminationReason, 0, len(reasons))
	for _, reason := range reasons {
		reason.Name = strings.TrimSpace(reason.Name)
		if !configIdentifier.MatchString(reason.ID) || !configText(reason.Name, 120) || seen[reason.ID] {
			return nil, invalid("invalid_termination_reasons", "终止原因的标识和名称须有效且不重复")
		}
		seen[reason.ID] = true
		normalized = append(normalized, reason)
	}
	return normalized, nil
}

const MaxSprintItemRelations = 10

func CloneSprintSettings(settings *SprintSettings) *SprintSettings {
	if settings == nil {
		return nil
	}
	return &SprintSettings{ItemRelationIDs: slices.Clone(settings.ItemRelationIDs)}
}

func NormalizeSprintSettings(settings *SprintSettings) (*SprintSettings, error) {
	if settings == nil {
		return nil, nil
	}
	if len(settings.ItemRelationIDs) == 0 || !validDefinitionIDs(settings.ItemRelationIDs, MaxSprintItemRelations) {
		return nil, invalid("invalid_sprint_settings", "迭代配置须包含 1 至 10 个不重复的有效关系标识")
	}
	return CloneSprintSettings(settings), nil
}

// SprintItemRelationTarget returns the linked item type ID when rel connects
// sprintTypeID to a distinct item type with a single-sprint limit on that item.
func SprintItemRelationTarget(rel Relation, sprintTypeID string) (string, bool) {
	switch {
	case rel.SourceTypeID == sprintTypeID && rel.TargetTypeID != sprintTypeID:
		if rel.TargetMax == nil || *rel.TargetMax != 1 {
			return "", false
		}
		return rel.TargetTypeID, true
	case rel.TargetTypeID == sprintTypeID && rel.SourceTypeID != sprintTypeID:
		if rel.SourceMax == nil || *rel.SourceMax != 1 {
			return "", false
		}
		return rel.SourceTypeID, true
	default:
		return "", false
	}
}

func ValidateProjectDefinitionSprintSettings(
	types []ProjectWorkItemType,
	workflows map[string]ProjectWorkflow,
	relations map[string]Relation,
	visit projectPublicationIssueVisitor,
) bool {
	relationOwners := make(map[string]string)
	itemTypeRelations := make(map[string]string)
	for _, kind := range types {
		if kind.Sprint == nil {
			continue
		}
		location := TemplatePublicationLocation{Section: "types", ID: kind.ID, Name: kind.Name}
		if kind.IsTask {
			if visit(invalid("invalid_sprint_settings", "任务类型不能配置为迭代类型"), location) {
				return true
			}
			continue
		}
		if _, err := NormalizeSprintSettings(kind.Sprint); err != nil {
			if visit(err, location) {
				return true
			}
			continue
		}
		for _, workflowID := range kind.WorkflowIDs {
			if wf, exists := workflows[workflowID]; exists && wf.NodeFlow != nil {
				if visit(invalid("invalid_sprint_settings", "迭代类型的流程须全部为状态流程，不能使用节点流程"), projectPublicationItem(location, wf.ID, wf.Name)) {
					return true
				}
			}
		}
		for _, relationID := range kind.Sprint.ItemRelationIDs {
			rel, exists := relations[relationID]
			relLocation := projectPublicationItem(location, relationID, rel.Name)
			if !exists {
				if visit(invalid("invalid_sprint_settings", "迭代配置引用了未定义的关系"), relLocation) {
					return true
				}
				continue
			}
			if (rel.SourceTypeID != kind.ID && rel.TargetTypeID != kind.ID) || rel.SourceTypeID == rel.TargetTypeID {
				if visit(invalid("invalid_sprint_settings", "迭代关系须连接当前迭代类型与另一工作项类型"), relLocation) {
					return true
				}
				continue
			}
			itemTypeID, singleSprint := SprintItemRelationTarget(rel, kind.ID)
			if !singleSprint {
				if visit(invalid("invalid_sprint_settings", "迭代关系须限制每个工作项最多属于一个迭代"), relLocation) {
					return true
				}
				continue
			}
			if owner, taken := relationOwners[relationID]; taken && owner != kind.ID {
				if visit(invalid("invalid_sprint_settings", "同一关系只能属于一个迭代类型"), relLocation) {
					return true
				}
				continue
			}
			relationOwners[relationID] = kind.ID
			if existing, taken := itemTypeRelations[itemTypeID]; taken && existing != relationID {
				if visit(invalid("invalid_sprint_settings", "同一工作项类型只能被一个迭代关系关联"), relLocation) {
					return true
				}
				continue
			}
			itemTypeRelations[itemTypeID] = relationID
		}
	}
	return false
}

func ValidateProjectConfigSprintSettings(config ProjectConfig, definition *ProjectDefinition) error {
	relations := indexBy(config.Relations, func(rel Relation) string { return rel.ID })
	var workflows map[string]ProjectWorkflow
	var defTypes map[string]ProjectWorkItemType
	if definition != nil {
		workflows = indexBy(definition.Workflows, func(wf ProjectWorkflow) string { return wf.ID })
		defTypes = indexBy(definition.Types, func(kind ProjectWorkItemType) string { return kind.ID })
	}
	relationOwners := make(map[string]string)
	itemTypeRelations := make(map[string]string)
	for _, kind := range config.Types {
		if kind.Sprint == nil {
			continue
		}
		if kind.IsTask {
			return invalid("invalid_sprint_settings", "任务类型不能配置为迭代类型")
		}
		if _, err := NormalizeSprintSettings(kind.Sprint); err != nil {
			return err
		}
		if defKind, ok := defTypes[kind.ID]; ok {
			for _, wfID := range defKind.WorkflowIDs {
				if wf, exists := workflows[wfID]; exists && wf.NodeFlow != nil {
					return invalid("invalid_sprint_settings", "迭代类型的流程须全部为状态流程，不能使用节点流程")
				}
			}
		}
		for _, relationID := range kind.Sprint.ItemRelationIDs {
			rel, exists := relations[relationID]
			if !exists {
				return invalid("invalid_sprint_settings", "迭代配置引用了未定义的关系")
			}
			if (rel.SourceTypeID != kind.ID && rel.TargetTypeID != kind.ID) || rel.SourceTypeID == rel.TargetTypeID {
				return invalid("invalid_sprint_settings", "迭代关系须连接当前迭代类型与另一工作项类型")
			}
			itemTypeID, singleSprint := SprintItemRelationTarget(rel, kind.ID)
			if !singleSprint {
				return invalid("invalid_sprint_settings", "迭代关系须限制每个工作项最多属于一个迭代")
			}
			if owner, taken := relationOwners[relationID]; taken && owner != kind.ID {
				return invalid("invalid_sprint_settings", "同一关系只能属于一个迭代类型")
			}
			relationOwners[relationID] = kind.ID
			if existing, taken := itemTypeRelations[itemTypeID]; taken && existing != relationID {
				return invalid("invalid_sprint_settings", "同一工作项类型只能被一个迭代关系关联")
			}
			itemTypeRelations[itemTypeID] = relationID
		}
	}
	return nil
}

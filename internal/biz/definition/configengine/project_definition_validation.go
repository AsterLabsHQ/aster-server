package configengine

import (
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func validateProjectPublication(config ProjectDefinition) (first error) {
	visitProjectPublicationIssues(config, func(err error, _ TemplatePublicationLocation) bool {
		first = err
		return true
	})
	return first
}

// ValidateProjectPublication validates a ProjectDefinition without DB lookups.
func ValidateProjectPublication(config ProjectDefinition) error {
	return validateProjectPublication(config)
}

// CollectProjectTemplatePublicationIssues collects structural and space-group issues on config.
func CollectProjectTemplatePublicationIssues(config ProjectDefinition, lookup SpaceGroupLookup, add func(error, TemplatePublicationLocation)) error {
	visitProjectPublicationIssues(config, func(err error, location TemplatePublicationLocation) bool {
		add(err, location)
		return false
	})
	return collectProjectPublicationGroupIssues(config, lookup, add)
}

type projectPublicationIssueVisitor = ProjectPublicationIssueVisitor

func collectProjectPublicationGroupIssues(config ProjectDefinition, lookup SpaceGroupLookup, add func(error, TemplatePublicationLocation)) error {
	type groupReference struct {
		location TemplatePublicationLocation
		ids      []string
		issue    error
	}
	allIDs := make(map[string]bool)
	var references []groupReference
	recordReference := func(location TemplatePublicationLocation, ids []string, issue error) {
		if len(ids) == 0 {
			return
		}
		for _, id := range ids {
			allIDs[id] = true
		}
		references = append(references, groupReference{location, ids, issue})
	}
	actionIssue, readWriteIssue := InvalidSpaceActionPolicyGroupReferences(), InvalidSpaceReadWriteGroupReferences()
	VisitSpaceActionPolicyGroups(config, func(kind ProjectWorkItemType, ids []string) {
		recordReference(TemplatePublicationLocation{Section: "types", ID: kind.ID, Name: kind.Name}, ids, actionIssue)
	})
	fields := indexBy(config.Fields, func(field ProjectField) string { return field.ID })
	VisitSpaceReadWriteGroupReferences(config, func(kind ProjectWorkItemType, itemID, itemName string, ids []string) {
		if itemName == "" {
			itemName = fields[itemID].Name
		}
		recordReference(TemplatePublicationLocation{Section: "types", ID: kind.ID, Name: kind.Name, ItemID: itemID, ItemName: itemName}, ids, readWriteIssue)
	})
	if len(allIDs) == 0 {
		return nil
	}
	existing, err := lookup(slices.Collect(maps.Keys(allIDs)))
	if err != nil {
		return err
	}
	for _, ref := range references {
		if slices.ContainsFunc(ref.ids, func(id string) bool { return !existing[id] }) {
			add(ref.issue, ref.location)
		}
	}
	return nil
}

func visitProjectPublicationIssues(config ProjectDefinition, visit projectPublicationIssueVisitor) {
	config, valid := VisitProjectReviewElementExpansion(config, visit)
	if !valid {
		return
	}
	types := indexBy(config.Types, func(kind ProjectWorkItemType) string { return kind.ID })
	fields := indexBy(config.Fields, func(field ProjectField) string { return field.ID })
	roles := indexBy(config.Roles, func(role ProjectRoleDefinition) string { return role.ID })
	workflows := indexBy(config.Workflows, func(workflow ProjectWorkflow) string { return workflow.ID })
	forms := indexBy(config.Forms, func(form ProjectForm) string { return form.ID })
	nodeResources := indexBy(config.NodeResources, func(resource ProjectNodeResource) string { return resource.ID })
	if VisitProjectNodeResourceIssues(config.NodeResources, roles, forms, visit) || VisitProjectTaskResourceIssues(config, visit) {
		return
	}
	relations := indexBy(config.Relations, func(relation Relation) string { return relation.ID })
	rollups := indexBy(config.Rollups, func(rollup ProjectRollup) string { return rollup.ID })
	boundFields := make(map[string]map[string]bool, len(types))
	restrictedFields := make(map[string]map[string]bool, len(types))
	// Validate definitions even before they are bound to a type. A second pass on
	// the bound fields checks that each formula can run with that type's inputs.
	definitions := make([]Field, 0, len(config.Fields))
	for _, field := range config.Fields {
		definitions = append(definitions, field.AsProjectField(false))
	}
	stop := false
	validateFormulaFieldsWithRollups(definitions, rollups, "", func(field Field, err error) bool {
		stop = visit(err, TemplatePublicationLocation{Section: "fields", ID: field.ID, Name: field.Name})
		return stop
	})
	if stop {
		return
	}
	for _, kind := range config.Types {
		location := TemplatePublicationLocation{Section: "types", ID: kind.ID, Name: kind.Name}
		bindings := make(map[string]bool, len(kind.FieldBindings))
		restricted := make(map[string]bool)
		typeFields := make([]Field, 0, len(kind.FieldBindings))
		for _, binding := range kind.FieldBindings {
			field, exists := fields[binding.FieldID]
			fieldLocation := projectPublicationItem(location, binding.FieldID, field.Name)
			if !exists {
				if visit(invalid("invalid_project_field_binding", "工作项类型引用了未定义的字段"), fieldLocation) {
					return
				}
				continue
			}
			if field.Kind == formulaFieldKind && (binding.Required || binding.DefaultValue != nil || len(binding.WriteRoleIDs) > 0 || len(binding.WriteGroupIDs) > 0) {
				if visit(readOnlyFormula(), fieldLocation) {
					return
				}
			}
			typeFields = append(typeFields, binding.AsProjectField(field))
			if binding.DefaultValue != nil {
				if err := validateProjectBoundDefault(field, binding); err != nil && visit(err, fieldLocation) {
					return
				}
			}
			bindings[binding.FieldID] = true
			if binding.HasReadRestrictions() {
				restricted[binding.FieldID] = true
			}
		}
		boundFields[kind.ID] = bindings
		restrictedFields[kind.ID] = restricted
		validateFormulaFieldsWithRollups(typeFields, rollups, kind.ID, func(field Field, err error) bool {
			stop = visit(err, projectPublicationItem(location, field.ID, field.Name))
			return stop
		})
		if stop {
			return
		}
		if len(kind.VisibilityRules) > 0 {
			conditionFields := make(map[string]Field, len(bindings))
			for id := range bindings {
				conditionFields[id] = fields[id].AsProjectField(false)
			}
			rules := CloneWorkItemVisibilityRules(kind.VisibilityRules)
			if err := NormalizeWorkItemVisibilityRules(rules, nil); err != nil && visit(err, location) {
				return
			}
			for i, rule := range rules {
				if err := ValidateWorkItemVisibilityRuleFields(rules[i:i+1], conditionFields); err != nil &&
					visit(err, projectPublicationItem(location, rule.ID, rule.Name)) {
					return
				}
			}
			for i, rule := range kind.VisibilityRules {
				withRule := kind
				withRule.VisibilityRules = kind.VisibilityRules[i : i+1]
				if err := ValidateWorkItemVisibilityRuleReferences(withRule, types, relations); err != nil && visit(err, projectPublicationItem(location, rule.ID, rule.Name)) {
					return
				}
			}
		}
		boundRoles := make(map[string]bool, len(kind.RoleIDs))
		for _, roleID := range kind.RoleIDs {
			if _, exists := roles[roleID]; !exists {
				if visit(invalid("invalid_project_role_binding", "工作项类型引用了未定义的流程角色"), projectPublicationItem(location, roleID, "")) {
					return
				}
				continue
			}
			boundRoles[roleID] = true
		}
		if err := ValidateWorkItemActionPolicyBindings(kind.ActionPolicy, boundRoles); err != nil && visit(err, location) {
			return
		}
		if kind.Baseline != nil {
			for _, roleID := range kind.Baseline.EditorRoleIDs {
				if !boundRoles[roleID] && visit(invalid("invalid_baseline_policy_roles", "基线编辑授权角色须绑定到该工作项类型"), projectPublicationItem(location, roleID, "")) {
					return
				}
			}
		}
		if err := ValidateProjectDefinitionOverallSchedule(kind, fields, roles); err != nil && visit(err, location) {
			return
		}
		if err := ValidateProjectTypeFormSelection(kind, forms, boundRoles); err != nil && visit(err, location) {
			return
		}
		for _, chart := range kind.DetailMetricCharts {
			if err := ValidatePublishedProjectDetailMetricChart(config, kind, chart); err != nil &&
				visit(err, projectPublicationItem(location, chart.Key, chart.Name)) {
				return
			}
		}
		if policy := kind.BusinessLineForm; policy != nil && policy.RequiredWhen != nil {
			condition := policy.RequiredWhen
			if err := ValidateProjectFormCondition(condition, fields, bindings, restricted); err != nil &&
				visit(invalid("invalid_business_line_form_condition", "业务线条件必填须使用此工作项类型公开可读的布尔字段或单选字段及有效选项"),
					projectPublicationItem(location, condition.FieldID, fields[condition.FieldID].Name)) {
				return
			}
		}
		for _, binding := range kind.FieldBindings {
			if !bindings[binding.FieldID] {
				continue
			}
			for _, roleIDs := range [][]string{binding.ReadRoleIDs, binding.WriteRoleIDs} {
				for _, roleID := range roleIDs {
					if !boundRoles[roleID] && visit(invalid("invalid_field_access_roles", "字段读写角色须绑定到该工作项类型"),
						projectPublicationItem(location, binding.FieldID, fields[binding.FieldID].Name)) {
						return
					}
				}
			}
		}
		if (len(kind.WorkflowIDs) > 0 || kind.DefaultWorkflowID != "") && !slices.Contains(kind.WorkflowIDs, kind.DefaultWorkflowID) &&
			visit(invalid("invalid_project_default_workflow", "请为拥有流程的工作项类型选择已绑定的默认流程"), location) {
			return
		}
		for _, rule := range kind.WorkflowSelectionRules {
			if err := ValidateWorkflowSelectionRule(rule, kind, fields, workflows, bindings, restricted); err != nil &&
				visit(err, projectPublicationItem(location, rule.ID, workflows[rule.WorkflowID].Name)) {
				return
			}
		}
		for _, rule := range kind.RoleDefaultRules {
			if err := ValidateRoleDefaultRule(rule, kind, fields, workflows, bindings, restricted, boundRoles); err != nil &&
				visit(err, projectPublicationItem(location, rule.ID, roles[rule.RoleID].Name)) {
				return
			}
		}
		for _, roleID := range slices.Sorted(maps.Keys(kind.RoleDefaultBusinessLineModes)) {
			role := roles[roleID]
			mode := kind.RoleDefaultBusinessLineModes[roleID]
			if (!ValidRoleDefaultBusinessLineMode(mode) || !boundRoles[roleID] || (mode == roleDefaultBusinessLineUnion && !role.Multiple)) &&
				visit(InvalidRoleDefaultBusinessLineMode(), projectPublicationItem(location, roleID, role.Name)) {
				return
			}
		}
		for _, roleID := range slices.Sorted(maps.Keys(kind.RoleAppearancePolicies)) {
			policy := kind.RoleAppearancePolicies[roleID]
			if err := ValidateRoleAppearancePolicy(roleID, policy, fields, bindings, restricted, boundRoles); err != nil &&
				visit(err, projectPublicationItem(location, roleID, roles[roleID].Name)) {
				return
			}
		}
		for _, field := range kind.CrossSpaceFields {
			if slices.ContainsFunc(field.WorkflowIDs, func(id string) bool { return !slices.Contains(kind.WorkflowIDs, id) || workflows[id].ID == "" }) &&
				visit(invalid("invalid_cross_space_field_workflow", "跨空间字段的流程须绑定在当前工作项类型"),
					projectPublicationItem(location, field.ID, field.Name)) {
				return
			}
		}
		if kind.PlanDeliverables != nil && !kind.IsTask && visit(invalidProjectPlanDeliverables(), location) {
			return
		}
		if err := ValidateProjectPlanDeliverables(kind.PlanDeliverables, kind.ID, bindings, fields, relations); err != nil && visit(err, location) {
			return
		}
		for _, workflowID := range kind.WorkflowIDs {
			workflow, exists := workflows[workflowID]
			if !exists {
				if visit(invalid("invalid_project_workflow_binding", "工作项类型引用了未定义的流程"), projectPublicationItem(location, workflowID, "")) {
					return
				}
				continue
			}
			// Incompatible assignments are repaired on the type or its workflow.
			workflowLocation := TemplatePublicationLocation{Section: "workflows", ID: workflow.ID, Name: workflow.Name,
				WorkItemTypeID: kind.ID, WorkItemTypeName: kind.Name}
			for _, edge := range workflow.Transitions {
				if err := validateProjectTransitionBinding(edge, kind.ID, boundRoles, forms); err != nil &&
					visit(err, projectTransitionLocation(workflow, workflowLocation, edge)) {
					return
				}
			}
			if workflow.NodeFlow != nil {
				if err := validateProjectPlanDraftRoles(workflow.NodeFlow.PlanDraftPermissions, boundRoles); err != nil && visit(err, workflowLocation) {
					return
				}
				for _, node := range workflow.NodeFlow.Nodes {
					if node.RequireActualWorkTime && !kind.Disabled && !WorkTimeTrackingAllowsNode(kind.WorkTimeTracking) &&
						visit(invalid("invalid_project_node_work_time", "使用必填实际工时节点的工作项类型须允许登记节点工时"),
							projectPublicationItem(workflowLocation, node.ID, node.Name)) {
						return
					}
					if err := ValidateProjectPlanDeliverables(node.PlanDeliverables, kind.ID, bindings, fields, relations); err != nil &&
						visit(err, projectPublicationItem(workflowLocation, node.ID, node.Name)) {
						return
					}
					if err := ValidateProjectNodeBinding(node, kind.ID, boundRoles, forms); err != nil &&
						visit(err, projectPublicationItem(workflowLocation, node.ID, node.Name)) {
						return
					}
					if issues := node.Issues; issues != nil {
						relation := relations[issues.RelationID]
						if relation.ID != "" && !ProjectReviewIssueRelationConnects(relation, kind.ID, issues.TypeID) &&
							visit(InvalidProjectNodeReviewIssueRelation(), projectPublicationItem(workflowLocation, node.ID, node.Name)) {
							return
						}
					}
					if err := ValidateNodeAssigneeDefaultConditions(node, fields, bindings, restricted); err != nil &&
						visit(err, projectPublicationItem(workflowLocation, node.ID, node.Name)) {
						return
					}
				}
				for _, edge := range workflow.NodeFlow.Edges {
					if edge.Condition != nil && !bindings[edge.Condition.FieldID] &&
						visit(invalid("invalid_project_node_condition", "节点分支条件字段须绑定到使用该流程的工作项类型"), projectNodeEdgeLocation(workflow.NodeFlow, workflowLocation, edge)) {
						return
					}
				}
				for _, edge := range workflow.NodeFlow.Edges {
					if edge.Condition != nil && restricted[edge.Condition.FieldID] &&
						visit(invalid("restricted_node_condition_field", "节点分支不能使用读取权限受限的字段"), projectNodeEdgeLocation(workflow.NodeFlow, workflowLocation, edge)) {
						return
					}
				}
			}
		}
	}
	if VisitProjectPlanDeliverableGenerationIssues(config, types, workflows, visit) {
		return
	}
	aggregateFields := ProjectAggregateFieldsByID(config.AggregateFields)
	for _, field := range config.AggregateFields {
		location := TemplatePublicationLocation{Section: "aggregateFields", ID: field.ID, Name: field.Name}
		if err := ValidateProjectAggregateFieldMappings(field, types, boundFields, fields); err != nil && visit(err, location) {
			return
		}
	}
	for _, form := range config.Forms {
		location := TemplatePublicationLocation{Section: "forms", ID: form.ID, Name: form.Name}
		kind, exists := types[form.TypeID]
		if !exists {
			if visit(invalid("invalid_project_form_type", "表单引用了未定义的工作项类型"), location) {
				return
			}
			continue
		}
		for _, roleID := range form.RequiredRoleIDs {
			if !slices.Contains(kind.RoleIDs, roleID) && visit(invalid("invalid_project_form_roles", "创建表单要求的角色须绑定到所属工作项类型"),
				projectPublicationItem(location, roleID, roles[roleID].Name)) {
				return
			}
		}
		for _, field := range form.Fields {
			fieldLocation := projectPublicationItem(location, field.FieldID, fields[field.FieldID].Name)
			if !boundFields[form.TypeID][field.FieldID] {
				if visit(invalid("invalid_project_form_field", "表单字段须绑定到所属工作项类型"), fieldLocation) {
					return
				}
				continue
			}
			if fields[field.FieldID].Kind == formulaFieldKind && (form.Context != "detail" || field.Required || field.RequiredWhen != nil || field.ReadOnlyWhen != nil) {
				if visit(invalid("invalid_formula_form", "公式字段只能作为详情表单的只读字段"), fieldLocation) {
					return
				}
			}
			for _, slot := range projectFormConditionSlots(&field) {
				if err := ValidateProjectFormCondition(*slot, fields, boundFields[form.TypeID], restrictedFields[form.TypeID]); err != nil && visit(err, fieldLocation) {
					return
				}
			}
		}
		if id := projectFormConditionCycle(form.Fields); id != "" &&
			visit(invalid("invalid_project_form_condition", "同一表单的字段条件不能循环引用"), projectPublicationItem(location, id, fields[id].Name)) {
			return
		}
		if form.DetailLayout != nil {
			for _, tab := range form.DetailLayout.Tabs {
				for _, view := range tab.RelatedViews {
					viewLocation := projectPublicationItem(location, view.ID, view.Name)
					if view.Mode == "tree" {
						if err := ValidateProjectRelatedTreeView(view, kind.ID, &config, boundFields[kind.ID], fields); err != nil && visit(err, viewLocation) {
							return
						}
						continue
					}
					if err := ValidateProjectRelatedView(view, kind, types, relations, boundFields, fields); err != nil {
						if visit(err, viewLocation) {
							return
						}
						continue
					}
					resolved, err := ResolveProjectRelatedViewAggregateColumns(view, kind.ID, relations, aggregateFields)
					if err == nil {
						err = ValidateProjectRelatedViewDefaultOperations(resolved)
					}
					if err != nil && visit(err, viewLocation) {
						return
					}
				}
			}
		}
	}
	for _, workflow := range config.Workflows {
		location := TemplatePublicationLocation{Section: "workflows", ID: workflow.ID, Name: workflow.Name}
		if workflow.NodeFlow != nil {
			if err := validateDefinedProjectPlanDraftRoles(workflow.NodeFlow.PlanDraftPermissions, roles); err != nil && visit(err, location) {
				return
			}
			for _, node := range workflow.NodeFlow.Nodes {
				if node.ResourceID != "" && nodeResources[node.ResourceID].ID == "" &&
					visit(invalid("invalid_project_node_resource_binding", "节点须引用当前配置中的节点资源"), projectPublicationItem(location, node.ID, node.Name)) {
					return
				}
			}
		}
		if graphLocation, err := validateProjectWorkflowGraph(workflow, location); err != nil && visit(err, graphLocation) {
			return
		}
		if workflow.NodeFlow != nil {
			for _, node := range workflow.NodeFlow.Nodes {
				if err := ValidateProjectNodeReferences(node, roles, forms); err != nil && visit(err, projectPublicationItem(location, node.ID, node.Name)) {
					return
				}
				if err := ValidateProjectNodeReviewIssueReferences(node.Issues, types, relations); err != nil && visit(err, projectPublicationItem(location, node.ID, node.Name)) {
					return
				}
				if err := ValidateNodeAssigneeDefaultConditions(node, fields, nil, nil); err != nil && visit(err, projectPublicationItem(location, node.ID, node.Name)) {
					return
				}
			}
			for _, edge := range workflow.NodeFlow.Edges {
				if err := ValidateProjectNodeConditionReference(edge.Condition, fields); err != nil && visit(err, projectNodeEdgeLocation(workflow.NodeFlow, location, edge)) {
					return
				}
			}
		}
		for _, edge := range workflow.Transitions {
			for _, roleID := range edge.RoleIDs {
				if _, exists := roles[roleID]; !exists &&
					visit(invalid("invalid_project_transition_role", "流转引用了未定义的流程角色"), projectTransitionLocation(workflow, location, edge)) {
					return
				}
			}
			if edge.FormID != "" && forms[edge.FormID].Context != "transition" &&
				visit(invalid("invalid_project_transition_form", "流转须引用已定义的流转表单"), projectTransitionLocation(workflow, location, edge)) {
				return
			}
		}
	}
	for _, relation := range config.Relations {
		location := TemplatePublicationLocation{Section: "relations", ID: relation.ID, Name: relation.Name}
		if types[relation.SourceTypeID].ID == "" || types[relation.TargetTypeID].ID == "" {
			if visit(invalid("invalid_project_relation_type", "关系两端须使用已定义的工作项类型"), location) {
				return
			}
			continue
		}
		if relation.TargetFieldID == "" && relation.TargetOptionID == "" {
			continue
		}
		field := fields[relation.TargetFieldID]
		if !boundFields[relation.TargetTypeID][relation.TargetFieldID] || field.Kind != "select" ||
			!slices.ContainsFunc(field.Options, func(option Option) bool { return option.ID == relation.TargetOptionID }) {
			if visit(invalid("invalid_project_relation_filter", "关系分类限制须使用绑定到目标类型的单选字段及有效选项"), location) {
				return
			}
			continue
		}
		if configmodel.OptionHasChildren(field.Options)[relation.TargetOptionID] {
			name := field.Name
			if name == "" {
				name = field.ID
			}
			if visit(invalid("field_option_has_children", "字段「"+name+"」只能选择最末级选项"), location) {
				return
			}
			continue
		}
		if restrictedFields[relation.TargetTypeID][relation.TargetFieldID] &&
			visit(invalid("restricted_relation_field", "关系分类限制不能使用读取权限受限的字段"), location) {
			return
		}
	}
	if ValidateProjectDefinitionSprintSettings(config.Types, workflows, relations, visit) {
		return
	}
	if VisitProjectHierarchyTreeIssues(config.HierarchyTrees, types, relations, visit) {
		return
	}
	for _, rollup := range config.Rollups {
		if err := ValidateProjectRollup(rollup, types, fields, boundFields, relations); err != nil &&
			visit(err, TemplatePublicationLocation{Section: "rollups", ID: rollup.ID, Name: rollup.Name}) {
			return
		}
	}
}

func projectPublicationItem(location TemplatePublicationLocation, id, name string) TemplatePublicationLocation {
	location.ItemID, location.ItemName = id, name
	return location
}

func projectTransitionLocation(workflow ProjectWorkflow, location TemplatePublicationLocation, edge ProjectWorkflowTransition) TemplatePublicationLocation {
	from, to := edge.From, edge.To
	for _, status := range workflow.Statuses {
		if status.ID == edge.From {
			from = status.Name
		}
		if status.ID == edge.To {
			to = status.Name
		}
	}
	return projectPublicationItem(location, edge.From+"/"+edge.To, from+" → "+to)
}

func projectNodeEdgeLocation(flow *ProjectNodeFlow, location TemplatePublicationLocation, edge ProjectNodeEdge) TemplatePublicationLocation {
	from, to := edge.From, edge.To
	for _, node := range flow.Nodes {
		if node.ID == edge.From {
			from = node.Name
		}
		if node.ID == edge.To {
			to = node.Name
		}
	}
	return projectPublicationItem(location, edge.From+"/"+edge.To, from+" → "+to)
}

func validateProjectBoundDefault(field ProjectField, binding ProjectFieldBinding) error {
	if field.Kind == attachmentFieldKind {
		return invalid("invalid_project_field_default", "附件字段不能在项目配置中预填附件")
	}
	resolved := field.AsProjectField(binding.Required)
	if FieldValueReferencesMembers(resolved, binding.DefaultValue) {
		return invalid("invalid_project_field_default", "成员字段不能在项目配置中预填具体成员")
	}
	if err := validateSnapshotFieldValue(resolved, binding.DefaultValue); err != nil {
		return invalid("invalid_project_field_default", "字段默认值须符合类型、必填和选项规则")
	}
	return workitemmodel.ValidateFieldValueOptionAvailability(resolved, nil, binding.DefaultValue)
}

func validateProjectTransitionBinding(edge ProjectWorkflowTransition, typeID string, roles map[string]bool, forms map[string]ProjectForm) error {
	for _, roleID := range edge.RoleIDs {
		if !roles[roleID] {
			return invalid("invalid_project_transition_role", "流转角色须绑定到使用该流程的工作项类型")
		}
	}
	if edge.FormID != "" {
		form := forms[edge.FormID]
		if form.TypeID != typeID || form.Context != "transition" {
			return invalid("invalid_project_transition_form", "流转表单须属于使用该流程的工作项类型")
		}
	}
	return nil
}

func validateProjectWorkflowGraph(workflow ProjectWorkflow, location TemplatePublicationLocation) (TemplatePublicationLocation, error) {
	graph := Workflow{InitialStatusID: workflow.InitialStatusID, Statuses: workflow.Statuses}
	for _, edge := range workflow.Transitions {
		graph.Transitions = append(graph.Transitions, WorkflowTransition{From: edge.From, To: edge.To})
	}
	if err := NormalizeWorkflowShape(&graph); err != nil {
		return location, err
	}
	for _, status := range graph.Statuses {
		if err := ValidateWorkflowStatusArchive(status, graph.InitialStatusID, workflow.NodeFlow != nil); err != nil {
			return projectPublicationItem(location, status.ID, status.Name), err
		}
	}
	if workflow.NodeFlow != nil {
		return ValidateProjectNodeFlowGraph(workflow, location)
	}
	next := make(map[string][]string, len(graph.Statuses))
	for _, edge := range graph.Transitions {
		next[edge.From] = append(next[edge.From], edge.To)
	}
	reachable := map[string]bool{graph.InitialStatusID: true}
	queue := []string{graph.InitialStatusID}
	for len(queue) > 0 {
		status := queue[0]
		queue = queue[1:]
		for _, target := range next[status] {
			if !reachable[target] {
				reachable[target] = true
				queue = append(queue, target)
			}
		}
	}
	if len(reachable) != len(graph.Statuses) {
		for _, status := range graph.Statuses {
			if !reachable[status.ID] {
				return projectPublicationItem(location, status.ID, status.Name), invalid("invalid_project_workflow_graph", "流程中的每个状态须能从初始状态到达")
			}
		}
	}
	return location, nil
}

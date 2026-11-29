package store

import (
	"context"
	"database/sql"
	"maps"
	"slices"
)

func validateSpacePublication(config SpaceConfiguration) (first error) {
	visitSpacePublicationIssues(config, func(err error, _ TemplatePublicationLocation) bool {
		first = err
		return true
	})
	return first
}

func collectSpaceTemplatePublicationIssues(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, config SpaceConfiguration, add func(error, TemplatePublicationLocation)) error {
	visitSpacePublicationIssues(config, func(err error, location TemplatePublicationLocation) bool {
		add(err, location)
		return false
	})
	return collectSpacePublicationGroupIssues(ctx, tx, tenantID, spaceID, config, add)
}

type spacePublicationIssueVisitor func(error, TemplatePublicationLocation) (stop bool)

func collectSpacePublicationGroupIssues(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, config SpaceConfiguration, add func(error, TemplatePublicationLocation)) error {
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
	actionIssue, readWriteIssue := invalidSpaceActionPolicyGroupReferences(), invalidSpaceReadWriteGroupReferences()
	visitSpaceActionPolicyGroups(config, func(kind SpaceType, ids []string) {
		recordReference(TemplatePublicationLocation{Section: "types", ID: kind.ID, Name: kind.Name}, ids, actionIssue)
	})
	fields := indexBy(config.Fields, func(field SpaceField) string { return field.ID })
	visitSpaceReadWriteGroupReferences(config, func(kind SpaceType, itemID, itemName string, ids []string) {
		if itemName == "" {
			itemName = fields[itemID].Name
		}
		recordReference(TemplatePublicationLocation{Section: "types", ID: kind.ID, Name: kind.Name, ItemID: itemID, ItemName: itemName}, ids, readWriteIssue)
	})
	if len(allIDs) == 0 {
		return nil
	}
	ids, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT id FROM tenant_permission_groups WHERE tenant_id = $1 AND id = ANY($2::text[])
		AND (space_id IS NULL OR space_id = $3)`, tenantID, slices.Collect(maps.Keys(allIDs)), spaceID)
	if err != nil {
		return err
	}
	existing := make(map[string]bool, len(ids))
	for _, id := range ids {
		existing[id] = true
	}
	for _, ref := range references {
		if slices.ContainsFunc(ref.ids, func(id string) bool { return !existing[id] }) {
			add(ref.issue, ref.location)
		}
	}
	return nil
}

func visitSpacePublicationIssues(config SpaceConfiguration, visit spacePublicationIssueVisitor) {
	types := indexBy(config.Types, func(kind SpaceType) string { return kind.ID })
	fields := indexBy(config.Fields, func(field SpaceField) string { return field.ID })
	roles := indexBy(config.Roles, func(role SpaceRole) string { return role.ID })
	workflows := indexBy(config.Workflows, func(workflow SpaceWorkflow) string { return workflow.ID })
	forms := indexBy(config.Forms, func(form SpaceForm) string { return form.ID })
	nodeResources := indexBy(config.NodeResources, func(resource SpaceNodeResource) string { return resource.ID })
	if visitSpaceNodeResourceIssues(config.NodeResources, roles, forms, visit) || visitSpaceTaskResourceIssues(config, visit) {
		return
	}
	relations := indexBy(config.Relations, func(relation Relation) string { return relation.ID })
	rollups := indexBy(config.Rollups, func(rollup SpaceRollup) string { return rollup.ID })
	boundFields := make(map[string]map[string]bool, len(types))
	restrictedFields := make(map[string]map[string]bool, len(types))
	// Validate definitions even before they are bound to a type. A second pass on
	// the bound fields checks that each formula can run with that type's inputs.
	definitions := make([]Field, 0, len(config.Fields))
	for _, field := range config.Fields {
		definitions = append(definitions, field.asProjectField(false))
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
			fieldLocation := spacePublicationItem(location, binding.FieldID, field.Name)
			if !exists {
				if visit(invalid("invalid_space_field_binding", "工作项类型引用了未定义的字段"), fieldLocation) {
					return
				}
				continue
			}
			if field.Kind == formulaFieldKind && (binding.Required || binding.DefaultValue != nil || len(binding.WriteRoleIDs) > 0 || len(binding.WriteGroupIDs) > 0) {
				if visit(readOnlyFormula(), fieldLocation) {
					return
				}
			}
			typeFields = append(typeFields, binding.asProjectField(field))
			if binding.DefaultValue != nil {
				if err := validateSpaceBoundDefault(field, binding); err != nil && visit(err, fieldLocation) {
					return
				}
			}
			bindings[binding.FieldID] = true
			if binding.hasReadRestrictions() {
				restricted[binding.FieldID] = true
			}
		}
		boundFields[kind.ID] = bindings
		restrictedFields[kind.ID] = restricted
		validateFormulaFieldsWithRollups(typeFields, rollups, kind.ID, func(field Field, err error) bool {
			stop = visit(err, spacePublicationItem(location, field.ID, field.Name))
			return stop
		})
		if stop {
			return
		}
		if len(kind.VisibilityRules) > 0 {
			conditionFields := make(map[string]Field, len(bindings))
			for id := range bindings {
				conditionFields[id] = fields[id].asProjectField(false)
			}
			rules := cloneWorkItemVisibilityRules(kind.VisibilityRules)
			if err := normalizeWorkItemVisibilityRules(rules, nil); err != nil && visit(err, location) {
				return
			}
			for i, rule := range rules {
				if err := validateWorkItemVisibilityRuleFields(rules[i:i+1], conditionFields); err != nil &&
					visit(err, spacePublicationItem(location, rule.ID, rule.Name)) {
					return
				}
			}
			for i, rule := range kind.VisibilityRules {
				withRule := kind
				withRule.VisibilityRules = kind.VisibilityRules[i : i+1]
				if err := validateWorkItemVisibilityRuleReferences(withRule, types, relations); err != nil && visit(err, spacePublicationItem(location, rule.ID, rule.Name)) {
					return
				}
			}
		}
		boundRoles := make(map[string]bool, len(kind.RoleIDs))
		for _, roleID := range kind.RoleIDs {
			if _, exists := roles[roleID]; !exists {
				if visit(invalid("invalid_space_role_binding", "工作项类型引用了未定义的流程角色"), spacePublicationItem(location, roleID, "")) {
					return
				}
				continue
			}
			boundRoles[roleID] = true
		}
		if err := validateWorkItemActionPolicyBindings(kind.ActionPolicy, boundRoles); err != nil && visit(err, location) {
			return
		}
		if err := validateSpaceOverallSchedule(kind, fields, roles); err != nil && visit(err, location) {
			return
		}
		if err := validateSpaceTypeFormSelection(kind, forms, boundRoles); err != nil && visit(err, location) {
			return
		}
		if policy := kind.BusinessLineForm; policy != nil && policy.RequiredWhen != nil {
			condition := policy.RequiredWhen
			if err := validateSpaceFormCondition(condition, fields, bindings, restricted); err != nil &&
				visit(invalid("invalid_business_line_form_condition", "业务线条件必填须使用此工作项类型公开可读的布尔字段或单选字段及有效选项"),
					spacePublicationItem(location, condition.FieldID, fields[condition.FieldID].Name)) {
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
						spacePublicationItem(location, binding.FieldID, fields[binding.FieldID].Name)) {
						return
					}
				}
			}
		}
		if (len(kind.WorkflowIDs) > 0 || kind.DefaultWorkflowID != "") && !slices.Contains(kind.WorkflowIDs, kind.DefaultWorkflowID) &&
			visit(invalid("invalid_space_default_workflow", "请为拥有流程的工作项类型选择已绑定的默认流程"), location) {
			return
		}
		for _, rule := range kind.WorkflowSelectionRules {
			if err := validateWorkflowSelectionRule(rule, kind, fields, workflows, bindings, restricted); err != nil &&
				visit(err, spacePublicationItem(location, rule.ID, workflows[rule.WorkflowID].Name)) {
				return
			}
		}
		for _, rule := range kind.RoleDefaultRules {
			if err := validateRoleDefaultRule(rule, kind, fields, workflows, bindings, restricted, boundRoles); err != nil &&
				visit(err, spacePublicationItem(location, rule.ID, roles[rule.RoleID].Name)) {
				return
			}
		}
		for _, roleID := range slices.Sorted(maps.Keys(kind.RoleDefaultBusinessLineModes)) {
			role := roles[roleID]
			mode := kind.RoleDefaultBusinessLineModes[roleID]
			if (!validRoleDefaultBusinessLineMode(mode) || !boundRoles[roleID] || (mode == roleDefaultBusinessLineUnion && !role.Multiple)) &&
				visit(invalidRoleDefaultBusinessLineMode(), spacePublicationItem(location, roleID, role.Name)) {
				return
			}
		}
		for _, roleID := range slices.Sorted(maps.Keys(kind.RoleAppearancePolicies)) {
			policy := kind.RoleAppearancePolicies[roleID]
			if err := validateRoleAppearancePolicy(roleID, policy, fields, bindings, restricted, boundRoles); err != nil &&
				visit(err, spacePublicationItem(location, roleID, roles[roleID].Name)) {
				return
			}
		}
		for _, field := range kind.CrossSpaceFields {
			if slices.ContainsFunc(field.WorkflowIDs, func(id string) bool { return !slices.Contains(kind.WorkflowIDs, id) || workflows[id].ID == "" }) &&
				visit(invalid("invalid_cross_space_field_workflow", "跨空间字段的流程须绑定在当前工作项类型"),
					spacePublicationItem(location, field.ID, field.Name)) {
				return
			}
		}
		if kind.PlanDeliverables != nil && !kind.IsTask && visit(invalidSpacePlanDeliverables(), location) {
			return
		}
		if err := validateSpacePlanDeliverables(kind.PlanDeliverables, kind.ID, bindings, fields, relations); err != nil && visit(err, location) {
			return
		}
		for _, workflowID := range kind.WorkflowIDs {
			workflow, exists := workflows[workflowID]
			if !exists {
				if visit(invalid("invalid_space_workflow_binding", "工作项类型引用了未定义的流程"), spacePublicationItem(location, workflowID, "")) {
					return
				}
				continue
			}
			// Incompatible assignments are repaired on the type or its workflow.
			workflowLocation := TemplatePublicationLocation{Section: "workflows", ID: workflow.ID, Name: workflow.Name,
				WorkItemTypeID: kind.ID, WorkItemTypeName: kind.Name}
			for _, edge := range workflow.Transitions {
				if err := validateSpaceTransitionBinding(edge, kind.ID, boundRoles, forms); err != nil &&
					visit(err, spaceTransitionLocation(workflow, workflowLocation, edge)) {
					return
				}
			}
			if workflow.NodeFlow != nil {
				if err := validateSpacePlanDraftRoles(workflow.NodeFlow.PlanDraftPermissions, boundRoles); err != nil && visit(err, workflowLocation) {
					return
				}
				for _, node := range workflow.NodeFlow.Nodes {
					if node.RequireActualWorkTime && !kind.Disabled && !workTimeTrackingAllowsNode(kind.WorkTimeTracking) &&
						visit(invalid("invalid_space_node_work_time", "使用必填实际工时节点的工作项类型须允许登记节点工时"),
							spacePublicationItem(workflowLocation, node.ID, node.Name)) {
						return
					}
					if err := validateSpacePlanDeliverables(node.PlanDeliverables, kind.ID, bindings, fields, relations); err != nil &&
						visit(err, spacePublicationItem(workflowLocation, node.ID, node.Name)) {
						return
					}
					if err := validateSpaceNodeBinding(node, kind.ID, boundRoles, forms); err != nil &&
						visit(err, spacePublicationItem(workflowLocation, node.ID, node.Name)) {
						return
					}
					if err := validateNodeAssigneeDefaultConditions(node, fields, bindings, restricted); err != nil &&
						visit(err, spacePublicationItem(workflowLocation, node.ID, node.Name)) {
						return
					}
				}
				for _, edge := range workflow.NodeFlow.Edges {
					if edge.Condition != nil && !bindings[edge.Condition.FieldID] &&
						visit(invalid("invalid_space_node_condition", "节点分支条件字段须绑定到使用该流程的工作项类型"), spaceNodeEdgeLocation(workflow.NodeFlow, workflowLocation, edge)) {
						return
					}
				}
				for _, edge := range workflow.NodeFlow.Edges {
					if edge.Condition != nil && restricted[edge.Condition.FieldID] &&
						visit(invalid("restricted_node_condition_field", "节点分支不能使用读取权限受限的字段"), spaceNodeEdgeLocation(workflow.NodeFlow, workflowLocation, edge)) {
						return
					}
				}
			}
		}
	}
	if visitSpacePlanDeliverableGenerationIssues(config, types, workflows, visit) {
		return
	}
	aggregateFields := spaceAggregateFieldsByID(config.AggregateFields)
	for _, field := range config.AggregateFields {
		location := TemplatePublicationLocation{Section: "aggregateFields", ID: field.ID, Name: field.Name}
		if err := validateSpaceAggregateFieldMappings(field, types, boundFields, fields); err != nil && visit(err, location) {
			return
		}
	}
	for _, form := range config.Forms {
		location := TemplatePublicationLocation{Section: "forms", ID: form.ID, Name: form.Name}
		kind, exists := types[form.TypeID]
		if !exists {
			if visit(invalid("invalid_space_form_type", "表单引用了未定义的工作项类型"), location) {
				return
			}
			continue
		}
		for _, roleID := range form.RequiredRoleIDs {
			if !slices.Contains(kind.RoleIDs, roleID) && visit(invalid("invalid_space_form_roles", "创建表单要求的角色须绑定到所属工作项类型"),
				spacePublicationItem(location, roleID, roles[roleID].Name)) {
				return
			}
		}
		for _, field := range form.Fields {
			fieldLocation := spacePublicationItem(location, field.FieldID, fields[field.FieldID].Name)
			if !boundFields[form.TypeID][field.FieldID] {
				if visit(invalid("invalid_space_form_field", "表单字段须绑定到所属工作项类型"), fieldLocation) {
					return
				}
				continue
			}
			if fields[field.FieldID].Kind == formulaFieldKind && (form.Context != "detail" || field.Required || field.RequiredWhen != nil) {
				if visit(invalid("invalid_formula_form", "公式字段只能作为详情表单的只读字段"), fieldLocation) {
					return
				}
			}
			if err := validateSpaceFormCondition(field.RequiredWhen, fields, boundFields[form.TypeID], restrictedFields[form.TypeID]); err != nil && visit(err, fieldLocation) {
				return
			}
		}
		if form.DetailLayout != nil {
			for _, tab := range form.DetailLayout.Tabs {
				for _, view := range tab.RelatedViews {
					viewLocation := spacePublicationItem(location, view.ID, view.Name)
					if err := validateSpaceRelatedView(view, kind, types, relations, boundFields, fields); err != nil {
						if visit(err, viewLocation) {
							return
						}
						continue
					}
					resolved, err := resolveSpaceRelatedViewAggregateColumns(view, kind.ID, relations, aggregateFields)
					if err == nil {
						err = validateSpaceRelatedViewDefaultOperations(resolved)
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
			if err := validateDefinedSpacePlanDraftRoles(workflow.NodeFlow.PlanDraftPermissions, roles); err != nil && visit(err, location) {
				return
			}
			for _, node := range workflow.NodeFlow.Nodes {
				if node.ResourceID != "" && nodeResources[node.ResourceID].ID == "" &&
					visit(invalid("invalid_space_node_resource_binding", "节点须引用当前配置中的节点资源"), spacePublicationItem(location, node.ID, node.Name)) {
					return
				}
			}
		}
		if graphLocation, err := validateSpaceWorkflowGraph(workflow, location); err != nil && visit(err, graphLocation) {
			return
		}
		if workflow.NodeFlow != nil {
			for _, node := range workflow.NodeFlow.Nodes {
				if err := validateSpaceNodeReferences(node, roles, forms); err != nil && visit(err, spacePublicationItem(location, node.ID, node.Name)) {
					return
				}
				if err := validateNodeAssigneeDefaultConditions(node, fields, nil, nil); err != nil && visit(err, spacePublicationItem(location, node.ID, node.Name)) {
					return
				}
			}
			for _, edge := range workflow.NodeFlow.Edges {
				if err := validateSpaceNodeConditionReference(edge.Condition, fields); err != nil && visit(err, spaceNodeEdgeLocation(workflow.NodeFlow, location, edge)) {
					return
				}
			}
		}
		for _, edge := range workflow.Transitions {
			for _, roleID := range edge.RoleIDs {
				if _, exists := roles[roleID]; !exists &&
					visit(invalid("invalid_space_transition_role", "流转引用了未定义的流程角色"), spaceTransitionLocation(workflow, location, edge)) {
					return
				}
			}
			if edge.FormID != "" && forms[edge.FormID].Context != "transition" &&
				visit(invalid("invalid_space_transition_form", "流转须引用已定义的流转表单"), spaceTransitionLocation(workflow, location, edge)) {
				return
			}
		}
	}
	for _, relation := range config.Relations {
		location := TemplatePublicationLocation{Section: "relations", ID: relation.ID, Name: relation.Name}
		if types[relation.SourceTypeID].ID == "" || types[relation.TargetTypeID].ID == "" {
			if visit(invalid("invalid_space_relation_type", "关系两端须使用已定义的工作项类型"), location) {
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
			if visit(invalid("invalid_space_relation_filter", "关系分类限制须使用绑定到目标类型的单选字段及有效选项"), location) {
				return
			}
			continue
		}
		if restrictedFields[relation.TargetTypeID][relation.TargetFieldID] &&
			visit(invalid("restricted_relation_field", "关系分类限制不能使用读取权限受限的字段"), location) {
			return
		}
	}
	for _, rollup := range config.Rollups {
		if err := validateSpaceRollup(rollup, types, fields, boundFields, relations); err != nil &&
			visit(err, TemplatePublicationLocation{Section: "rollups", ID: rollup.ID, Name: rollup.Name}) {
			return
		}
	}
}

func spacePublicationItem(location TemplatePublicationLocation, id, name string) TemplatePublicationLocation {
	location.ItemID, location.ItemName = id, name
	return location
}

func spaceTransitionLocation(workflow SpaceWorkflow, location TemplatePublicationLocation, edge SpaceWorkflowTransition) TemplatePublicationLocation {
	from, to := edge.From, edge.To
	for _, status := range workflow.Statuses {
		if status.ID == edge.From {
			from = status.Name
		}
		if status.ID == edge.To {
			to = status.Name
		}
	}
	return spacePublicationItem(location, edge.From+"/"+edge.To, from+" → "+to)
}

func spaceNodeEdgeLocation(flow *SpaceNodeFlow, location TemplatePublicationLocation, edge SpaceNodeEdge) TemplatePublicationLocation {
	from, to := edge.From, edge.To
	for _, node := range flow.Nodes {
		if node.ID == edge.From {
			from = node.Name
		}
		if node.ID == edge.To {
			to = node.Name
		}
	}
	return spacePublicationItem(location, edge.From+"/"+edge.To, from+" → "+to)
}

func validateSpaceBoundDefault(field SpaceField, binding SpaceFieldBinding) error {
	if field.Kind == attachmentFieldKind {
		return invalid("invalid_space_field_default", "附件字段不能在空间配置中预填附件")
	}
	if fieldValueReferencesMembers(field.asProjectField(binding.Required), binding.DefaultValue) {
		return invalid("invalid_space_field_default", "成员字段不能在空间配置中预填具体成员")
	}
	if err := validateSnapshotFieldValue(field.asProjectField(binding.Required), binding.DefaultValue); err != nil {
		return invalid("invalid_space_field_default", "字段默认值须符合类型、必填和选项规则")
	}
	return nil
}

func validateSpaceTransitionBinding(edge SpaceWorkflowTransition, typeID string, roles map[string]bool, forms map[string]SpaceForm) error {
	for _, roleID := range edge.RoleIDs {
		if !roles[roleID] {
			return invalid("invalid_space_transition_role", "流转角色须绑定到使用该流程的工作项类型")
		}
	}
	if edge.FormID != "" {
		form := forms[edge.FormID]
		if form.TypeID != typeID || form.Context != "transition" {
			return invalid("invalid_space_transition_form", "流转表单须属于使用该流程的工作项类型")
		}
	}
	return nil
}

func validateSpaceWorkflowGraph(workflow SpaceWorkflow, location TemplatePublicationLocation) (TemplatePublicationLocation, error) {
	graph := Workflow{InitialStatusID: workflow.InitialStatusID, Statuses: workflow.Statuses}
	for _, edge := range workflow.Transitions {
		graph.Transitions = append(graph.Transitions, WorkflowTransition{From: edge.From, To: edge.To})
	}
	if err := normalizeWorkflowShape(&graph); err != nil {
		return location, err
	}
	for _, status := range graph.Statuses {
		if err := validateWorkflowStatusArchive(status, graph.InitialStatusID, workflow.NodeFlow != nil); err != nil {
			return spacePublicationItem(location, status.ID, status.Name), err
		}
	}
	if workflow.NodeFlow != nil {
		return validateSpaceNodeFlowGraph(workflow, location)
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
				return spacePublicationItem(location, status.ID, status.Name), invalid("invalid_space_workflow_graph", "流程中的每个状态须能从初始状态到达")
			}
		}
	}
	return location, nil
}

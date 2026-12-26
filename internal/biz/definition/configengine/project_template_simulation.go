package configengine

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const templateSimulationRecordID = "template-simulation"

func validateDefinitionSimulationInput(input TemplateSimulationInput) error {
	if input.DraftRevision < 1 || !configIdentifier.MatchString(input.TypeID) ||
		(input.WorkflowID != "" && !configIdentifier.MatchString(input.WorkflowID)) {
		return invalid("invalid_template_simulation", "请提供模板草稿修订、工作项类型和有效的工作流标识")
	}
	if len(input.Steps) > 50 || len(input.Values) > 80 {
		return invalid("template_simulation_limit", "每次模拟最多提交 80 个样例字段和 50 步操作")
	}
	if len(input.NodeAssigneeBindings) > maxProjectRoleDefaultBindings {
		return invalid("invalid_template_node_assignee_bindings", "样例人员映射最多支持 200 个映射键")
	}
	for key, members := range input.NodeAssigneeBindings {
		if !configIdentifier.MatchString(key) || members == nil || !validDefinitionIDs(members, maxProjectRoleDefaultMembers) {
			return invalid("invalid_template_node_assignee_bindings", "样例映射键须有效，每个映射最多包含 50 个不同的样例成员")
		}
	}
	for _, step := range input.Steps {
		if len(step.Values) > 80 {
			return invalid("template_simulation_limit", "每步模拟最多提交 80 个样例字段")
		}
	}
	return validateTemplateSimulationDeliverableInput(input)
}

// BusinessLineSelection carries the resolved space business line for simulation.
type BusinessLineSelection struct {
	ID                  string
	RoutingKey          string
	AncestorRoutingKeys []string
}

// BusinessLineResolver resolves a space business line choice without executing SQL inside configengine.
type BusinessLineResolver func(form *ProjectBusinessLineForm, values map[string]json.RawMessage, lineID string, skipDefault bool) (BusinessLineSelection, error)

// SimulationOptions customizes definition simulation (project draft vs template draft).
type SimulationOptions struct {
	RoleDefaultBindings map[string][]string
	ResolveBusinessLine BusinessLineResolver
}

// ReplayDefinitionSimulation simulates creating and advancing a work item against a template/definition bundle.
func ReplayDefinitionSimulation(bundle TemplateBundle, input TemplateSimulationInput, options SimulationOptions) (TemplateSimulationResult, error) {
	contents := projectTemplateContents{config: bundle.Config, definition: bundle.Definition, views: bundle.Views}
	return replayDefinitionSimulation(contents, input, options)
}

func replayDefinitionSimulation(contents projectTemplateContents, input TemplateSimulationInput,
	options SimulationOptions,
) (TemplateSimulationResult, error) {
	kind, exists := indexBy(contents.config.Types, func(kind Type) string { return kind.ID })[input.TypeID]
	if !exists {
		message := "请选择模板内的工作项类型"
		if options.RoleDefaultBindings != nil {
			message = "请选择草稿内的工作项类型"
		}
		return TemplateSimulationResult{}, invalid("unknown_type", message)
	}
	workflow := kind.Workflow
	if workflow == nil {
		workflow = DefaultWorkflow()
	}
	fields := indexBy(kind.Fields, func(field Field) string { return field.ID })
	definition := contents.definition
	if err := validateProjectPublication(definition); err != nil {
		return TemplateSimulationResult{}, err
	}
	spaceKind, err := configuredProjectType(definition, kind.ID)
	if err != nil {
		return TemplateSimulationResult{}, err
	}
	fields = projectTypeFields(definition, spaceKind)
	record := Record{ID: templateSimulationRecordID, TypeID: kind.ID, Revision: 1,
		RoleDefinitions: projectWorkflowRoleDefinitions(definition, spaceKind)}
	var creationErr error
	if kind.Disabled {
		creationErr = workItemTypeDisabled()
	} else {
		creationErr = prepareTemplateSimulationRecord(&record, contents.definition, spaceKind, input)
	}
	var selection BusinessLineSelection
	if creationErr == nil && options.ResolveBusinessLine != nil {
		selection, creationErr = options.ResolveBusinessLine(spaceKind.BusinessLineForm, record.Values, input.BusinessLineID, input.SkipBusinessLineDefault)
		var failure *Error
		if errors.As(creationErr, &failure) && failure.Code == "invalid_business_line" {
			return TemplateSimulationResult{}, creationErr
		}
		record.BusinessLineID = selection.ID
	}
	workflowID := SelectRecordCreationWorkflowForBusinessLine(spaceKind, input.WorkflowID, record.Values, selection.RoutingKey)
	if creationErr == nil {
		var inactive []string
		inactive, creationErr = effectiveInactiveRecordRoleIDs(spaceKind, input.RoleAppearanceOverrides, selection.RoutingKey, record.Values)
		record.SetInactiveRoleIDs(inactive)
	}
	if creationErr == nil {
		creationErr = validateInactiveRoleAssignments(record.RoleAssignments, record.InactiveRoleIDs())
	}
	if creationErr == nil && options.RoleDefaultBindings == nil {
		creationErr = ValidateCreateFormRoles(contents.definition, spaceKind, record.RoleAssignments, record.InactiveRoleIDs()...)
	}
	flow, err := buildRecordFlow(definition, spaceKind, workflowID, workflow)
	if err != nil {
		return TemplateSimulationResult{}, err
	}
	applyRecordFlowSnapshot(flow, &record, workflowID)
	record.Status = flow.InitialStatusID
	if creationErr == nil && options.RoleDefaultBindings != nil {
		creationErr = applyRecordRoleDefaultsFromBindings(spaceKind, input.RoleAssignments, &record, options.RoleDefaultBindings,
			selection.RoutingKey, selection.AncestorRoutingKeys...)
		if creationErr == nil {
			creationErr = ValidateCreateFormRoles(definition, spaceKind, record.RoleAssignments, record.InactiveRoleIDs()...)
		}
	}
	var deliverables templateSimulationDeliverables
	if creationErr == nil {
		deliverables, err = loadTemplateSimulationDeliverables(spaceKind, flow.NodeFlow, input, maps.Clone(record.Values))
		if err != nil {
			return TemplateSimulationResult{}, err
		}
		if deliverables.taskBlock != nil && statusCategory(record.Workflow, record.Status) == "done" {
			creationErr = deliverables.taskBlock
		}
	}
	var nodeAssignees map[string][]string
	if creationErr == nil {
		nodeAssignees, creationErr = templateSimulationNodeAssignees(flow.NodeFlow, record, selection.RoutingKey, input.NodeAssignees, input.NodeAssigneeBindings)
	}
	var taskTemplateID string
	if creationErr == nil {
		taskTemplateID, creationErr = checkSimulatedTaskTemplateTargets(record, contents.config)
	}
	result := TemplateSimulationResult{DraftRevision: input.DraftRevision, TypeID: kind.ID, WorkflowID: workflowID, BusinessLineID: selection.ID,
		TaskTemplateID: taskTemplateID, Mode: "status", Statuses: sliceOrEmpty(flow.Statuses), Values: map[string]json.RawMessage{},
		RoleDefinitions: sliceOrEmpty(record.RoleDefinitions), RoleAssignments: map[string][]string{},
		Transitions: sliceOrEmpty(record.FlowTransitions), Steps: []TemplateSimulationStepResult{}}
	var nodeState recordNodeState
	if flow.NodeFlow != nil {
		result.Mode = "node"
		nodeState = newRecordNodeState(*flow.NodeFlow)
	}
	if creationErr != nil {
		if issue := templateSimulationIssue(creationErr); issue != nil {
			result.CreationIssue = issue
			return result, nil
		}
		return TemplateSimulationResult{}, creationErr
	}
	if flow.NodeFlow != nil {
		advanceTemplateSimulationDeliverableNodes(&record, flow, &nodeState, deliverables)
	}
	for i, step := range input.Steps {
		var err error
		switch {
		case result.Archived:
			err = conflict("record_archived", "样例工作项已在进入该状态时归档，无法继续流转")
		case !configIdentifier.MatchString(step.ActorID):
			err = invalid("invalid_template_simulation_actor", "请选择有效的样例成员标识")
		case flow.NodeFlow != nil:
			detail := DefinitionRecordForm(definition, workitemmodel.SelectedDetailFormID(spaceKind, step.ActorID, record.RoleAssignments, selection.RoutingKey))
			err = templateSimulationNodeStep(&record, flow, fields, detail, &nodeState, step, nodeAssignees[step.NodeID], deliverables)
			if err == nil {
				advanceTemplateSimulationDeliverableNodes(&record, flow, &nodeState, deliverables)
			}
		default:
			detail := DefinitionRecordForm(definition, workitemmodel.SelectedDetailFormID(spaceKind, step.ActorID, record.RoleAssignments, selection.RoutingKey))
			err = templateSimulationStatusStep(&record, fields, detail, step, deliverables.taskBlock)
			if err == nil {
				// Replay the configured effect after the logical transition. Live
				// archive permission and dependency checks run in the write command.
				result.Archived = statusArchivesOnEnter(record.Workflow, record.Status)
			}
		}
		entry := TemplateSimulationStepResult{Index: i, Status: record.Status, Accepted: err == nil, Archived: result.Archived}
		if err != nil {
			entry.Issue = templateSimulationIssue(err)
			if entry.Issue == nil {
				return TemplateSimulationResult{}, err
			}
		}
		result.Steps = append(result.Steps, entry)
		if err != nil {
			break
		}
	}
	result.Status, result.Values, result.RoleAssignments = record.Status, record.Values, record.RoleAssignments
	if flow.NodeFlow != nil {
		projected := projectRecordNodeFlow(record, flow, nodeState)
		projectSimulatedReviewElementBindings(&projected.NodeFlow, definition, workflowID)
		for i, definition := range flow.NodeFlow.Nodes {
			mode := EffectiveNodeAssigneeMode(definition)
			if mode == NodeAssigneeModeDirect || mode == NodeAssigneeModeRoleScope {
				projected.Nodes[i].AssigneeMode = mode
				projected.Nodes[i].AssigneeIDs = slices.Sorted(slices.Values(nodeAssignees[definition.ID]))
			}
		}
		result.NodeFlow = &projected
	}
	return result, nil
}

func projectSimulatedReviewElementBindings(projected *ProjectNodeFlow, definition ProjectDefinition, workflowID string) {
	if len(definition.ReviewElements) == 0 {
		return
	}
	index := slices.IndexFunc(definition.Workflows, func(workflow ProjectWorkflow) bool { return workflow.ID == workflowID })
	authored := definition.Workflows[index].NodeFlow
	resources := indexBy(definition.NodeResources, func(resource ProjectNodeResource) string { return resource.ID })
	projected.Nodes = slices.Clone(projected.Nodes)
	// Replay uses compiled gates. The response keeps the original reference shapes
	// and lists inherited bindings alongside the node's own bindings.
	for i, node := range authored.Nodes {
		effective := projected.Nodes[i].PlanDeliverables
		if effective == nil || !slices.ContainsFunc(effective.Generate, func(entry ProjectPlanDeliverableGeneration) bool {
			return entry.ElementKey != ""
		}) {
			continue
		}
		plan := *effective
		plan.Generate = nil
		if resource := resources[node.ResourceID].PlanDeliverables; resource != nil {
			plan.Generate = slices.Clone(resource.Generate)
		}
		if node.PlanDeliverables != nil {
			plan.Generate = append(plan.Generate, node.PlanDeliverables.Generate...)
		}
		projected.Nodes[i].PlanDeliverables = &plan
	}
}

func templateSimulationNodeAssignees(flow *ProjectNodeFlow, record Record, businessLineKey string, explicit, bindings map[string][]string) (map[string][]string, error) {
	if err := validateTemplateSimulationNodeAssignees(flow, record.RoleAssignments, explicit); err != nil {
		return nil, err
	}
	if flow == nil {
		return nil, nil
	}
	assignees := make(map[string][]string, len(flow.Nodes))
	maps.Copy(assignees, explicit)
	for _, node := range flow.Nodes {
		if _, supplied := explicit[node.ID]; supplied || node.AssigneeDefaults == nil {
			continue
		}
		members, err := resolveNodeAssigneeDefaults(node, record, businessLineKey, bindings)
		if err != nil {
			return nil, err
		}
		assignees[node.ID] = members
	}
	return assignees, nil
}

func checkSimulatedTaskTemplateTargets(record Record, config ProjectConfig) (string, error) {
	matches, defaults := collectSimulatedTaskTemplateCandidates(record, config.TaskTemplates)
	template := defaults[0]
	if template == nil {
		template = defaults[1]
	}
	if len(matches) > 0 {
		best := slices.MinFunc(matches, compareSimulatedTaskTemplateConditions)
		template = &best
	}
	if template == nil {
		return "", nil
	}
	disabled := make(map[string]bool)
	for _, kind := range config.Types {
		if kind.Disabled {
			disabled[kind.ID] = true
		}
	}
	if hasDisabledTaskTemplateTarget(*template, disabled) {
		return template.ID, conflict(workItemTypeDisabledCode, "自动匹配的任务模板「"+template.Name+"」包含已停用的子任务类型")
	}
	return template.ID, nil
}

func collectSimulatedTaskTemplateCandidates(parent Record, templates []TaskTemplate) ([]TaskTemplate, [2]*TaskTemplate) {
	var defaults [2]*TaskTemplate
	matches := make([]TaskTemplate, 0)
	for _, template := range templates {
		if template.ParentTypeID != parent.TypeID || !template.MatchesParentWorkflow(parent.WorkflowID) {
			continue
		}
		if template.DefaultOnCreate {
			if template.ParentWorkflowID != "" {
				defaults[0] = &template
			} else {
				defaults[1] = &template
			}
			continue
		}
		condition := template.CreateCondition
		if condition == nil {
			continue
		}
		var option string
		if json.Unmarshal(parent.Values[condition.FieldID], &option) == nil && option == condition.OptionID {
			matches = append(matches, template)
		}
	}
	return matches, defaults
}

func compareSimulatedTaskTemplateConditions(a, b TaskTemplate) int {
	if delta := a.CreateCondition.Priority - b.CreateCondition.Priority; delta != 0 {
		return delta
	}
	return len(b.ParentWorkflowID) - len(a.ParentWorkflowID)
}

func prepareTemplateSimulationRecord(record *Record, definition ProjectDefinition, kind ProjectWorkItemType, input TemplateSimulationInput) error {
	roles := indexBy(record.RoleDefinitions, func(role ProjectRoleDefinition) string { return role.ID })
	assignments, err := normalizeRecordRoles(input.RoleAssignments)
	if err != nil {
		return err
	}
	record.RoleAssignments = make(map[string][]string, len(assignments))
	for id, members := range assignments {
		role, exists := roles[id]
		if !exists {
			return invalid("invalid_record_role", "请选择工作项允许分配的流程角色")
		}
		if !role.Multiple && len(members) > 1 {
			return invalid("invalid_role_cardinality", "单人流程角色只能分配给一名样例成员")
		}
		if len(members) != 0 {
			record.RoleAssignments[id] = members
		}
	}
	record.Values, err = workitemmodel.RecordCreationValues(input.Values, nil, definition, kind)
	if err != nil {
		return err
	}
	return ValidateCreateFormFields(definition, kind, record.Values)
}

func templateSimulationIssue(err error) *ConfigurationIssue {
	var issue *Error
	if !errors.As(err, &issue) {
		return nil
	}
	return &ConfigurationIssue{Code: issue.Code, Message: issue.Message}
}

func templateSimulationStatusStep(record *Record, fields map[string]Field, detail *ProjectForm, step TemplateSimulationStep, taskBlock error) error {
	if step.Action != "transition" || !configIdentifier.MatchString(step.TargetStatusID) || step.NodeID != "" || step.TargetNodeID != "" || step.Reason != "" {
		return invalid("invalid_template_simulation_step", "状态流程需要选择目标状态")
	}
	form, err := authorizeRecordTransition(Principal{MemberID: step.ActorID}, *record, step.TargetStatusID)
	if err != nil {
		return err
	}
	if err := checkTemplateSimulationFieldWrites(*record, step.ActorID, fields, step.Values); err != nil {
		return err
	}
	values, _, err := applyTemplateSimulationForm(record.Values, fields, step.Values, form, detail)
	if err != nil {
		return err
	}
	if taskBlock != nil && statusCategory(record.Workflow, record.Status) != "done" && statusCategory(record.Workflow, step.TargetStatusID) == "done" {
		return taskBlock
	}
	record.Status, record.Values = step.TargetStatusID, values
	record.Revision++
	return nil
}

func checkTemplateSimulationFieldWrites(record Record, actorID string, fields map[string]Field, input map[string]json.RawMessage) error {
	allows := func(roles, groups []string) bool {
		return len(roles)+len(groups) == 0 || slices.ContainsFunc(roles, func(roleID string) bool {
			return slices.Contains(record.RoleAssignments[roleID], actorID)
		})
	}
	for id := range input {
		field := fields[id]
		if !allows(field.ReadRoleIDs, field.ReadGroupIDs) || !allows(field.WriteRoleIDs, field.WriteGroupIDs) {
			return fieldWriteForbidden()
		}
	}
	return nil
}

func applyTemplateSimulationForm(before map[string]json.RawMessage, fields map[string]Field, input map[string]json.RawMessage, form *RecordTransitionForm, detail *ProjectForm) (values, branchValues map[string]json.RawMessage, err error) {
	effectiveFields := fields
	if workitemmodel.HasRecordFormEditRules(detail) {
		merged := workitemmodel.RecordFormEditValues(fields, form, before, nil, input)
		if err := workitemmodel.ValidateRecordFormWrites(detail, before, merged, input); err != nil {
			return nil, nil, err
		}
		hidden := workitemmodel.HiddenRecordFormFields(detail, merged)
		if len(hidden) > 0 {
			effectiveFields = maps.Clone(fields)
			for id := range hidden {
				field := effectiveFields[id]
				field.Required = false
				effectiveFields[id] = field
			}
			form = workitemmodel.VisibleTransitionRequirements(form, hidden)
		}
	}
	values = maps.Clone(before)
	submissionOnly, err := applyRecordTransitionForm(values, effectiveFields, input, form, make(map[string]struct{}))
	if err != nil {
		return nil, nil, err
	}
	if err := workitemmodel.ValidateDetailFormEdit(detail, effectiveFields, before, values, nil, input); err != nil {
		return nil, nil, err
	}
	return values, recordTransitionBranchValues(values, submissionOnly), nil
}

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
)

const templateSimulationRecordID = "template-simulation"

type TemplateSimulationInput struct {
	DraftRevision               int64                      `json:"draftRevision"`
	TypeID                      string                     `json:"typeId"`
	WorkflowID                  string                     `json:"workflowId,omitempty"`
	BusinessLineID              string                     `json:"businessLineId,omitempty"`
	SkipBusinessLineDefault     bool                       `json:"skipBusinessLineDefault,omitempty"`
	Values                      map[string]json.RawMessage `json:"values,omitempty"`
	RoleAssignments             map[string][]string        `json:"roleAssignments,omitempty"`
	NodeAssignees               map[string][]string        `json:"nodeAssignees,omitempty"`
	NodeAssigneeBindings        map[string][]string        `json:"nodeAssigneeBindings,omitempty"`
	RoleAppearanceOverrides     map[string]bool            `json:"roleAppearanceOverrides,omitempty"`
	CompletedTaskDeliverableIDs []string                   `json:"completedTaskDeliverableIds,omitempty"`
	CompletedNodeDeliverableIDs map[string][]string        `json:"completedNodeDeliverableIds,omitempty"`
	// Trimmed elements stay detached when a new node attempt opens in the same workflow epoch.
	TrimmedNodeElementKeys map[string][]string `json:"trimmedNodeElementKeys,omitempty"`
	// Deliverable outcomes are the conclusions completed deliverables reached, keyed by binding,
	// for deliverables that require a conclusion. A missing outcome is an unconcluded deliverable.
	TaskDeliverableOutcomes map[string]string            `json:"taskDeliverableOutcomes,omitempty"`
	NodeDeliverableOutcomes map[string]map[string]string `json:"nodeDeliverableOutcomes,omitempty"`
	Steps                   []TemplateSimulationStep     `json:"steps,omitempty"`
}

type TemplateSimulationStep struct {
	ActorID            string                     `json:"actorId"`
	Action             string                     `json:"action"`
	TargetStatusID     string                     `json:"targetStatusId,omitempty"`
	NodeID             string                     `json:"nodeId,omitempty"`
	TargetNodeID       string                     `json:"targetNodeId,omitempty"`
	Reason             string                     `json:"reason,omitempty"`
	Values             map[string]json.RawMessage `json:"values,omitempty"`
	WorkTimeRegistered bool                       `json:"workTimeRegistered,omitempty"`
	// Conclusion inputs mirror a real confirmation of a review node.
	ConclusionID        string `json:"conclusionId,omitempty"`
	Comment             string `json:"comment,omitempty"`
	OverallConclusionID string `json:"overallConclusionId,omitempty"`
}

type TemplateSimulationStepResult struct {
	Index    int                 `json:"index"`
	Status   string              `json:"status"`
	Accepted bool                `json:"accepted"`
	Archived bool                `json:"archived,omitempty"`
	Issue    *ConfigurationIssue `json:"issue,omitempty"`
}

type TemplateSimulationResult struct {
	DraftRevision   int64                          `json:"draftRevision"`
	TypeID          string                         `json:"typeId"`
	WorkflowID      string                         `json:"workflowId,omitempty"`
	BusinessLineID  string                         `json:"businessLineId,omitempty"`
	TaskTemplateID  string                         `json:"taskTemplateId,omitempty"`
	Mode            string                         `json:"mode"`
	Status          string                         `json:"status,omitempty"`
	Archived        bool                           `json:"archived,omitempty"`
	Statuses        []WorkflowStatus               `json:"statuses"`
	Values          map[string]json.RawMessage     `json:"values"`
	RoleAssignments map[string][]string            `json:"roleAssignments"`
	RoleDefinitions []ProjectRoleDefinition        `json:"roleDefinitions"`
	Transitions     []RecordFlowTransition         `json:"transitions"`
	NodeFlow        *RecordNodeFlow                `json:"nodeFlow,omitempty"`
	Steps           []TemplateSimulationStepResult `json:"steps"`
	CreationIssue   *ConfigurationIssue            `json:"creationIssue,omitempty"`
}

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

func (s *Store) SimulateTemplateDraft(ctx context.Context, actor Principal, templateID string, input TemplateSimulationInput) (TemplateSimulationResult, error) {
	if err := validateDefinitionSimulationInput(input); err != nil {
		return TemplateSimulationResult{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return TemplateSimulationResult{}, err
	}
	defer tx.Rollback()
	root, err := loadProjectTemplateRoot(ctx, tx, actor, templateID, true, false)
	if err != nil {
		return TemplateSimulationResult{}, err
	}
	_, contents, err := loadProjectTemplatePublicationDraft(ctx, tx, actor.TenantID, root, input.DraftRevision)
	if err != nil {
		return TemplateSimulationResult{}, err
	}
	result, err := replayTemplateSimulation(ctx, tx, actor.TenantID, root.SpaceID, contents, input)
	if err != nil {
		return TemplateSimulationResult{}, err
	}
	return result, tx.Commit()
}

func replayTemplateSimulation(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, contents projectTemplateContents, input TemplateSimulationInput) (TemplateSimulationResult, error) {
	return replayDefinitionSimulation(ctx, tx, tenantID, spaceID, contents, input, definitionSimulationOptions{})
}

type definitionSimulationOptions struct {
	// A project supplies its effective defaults, including an empty map. A
	// template has no project-level default people to apply.
	roleDefaultBindings map[string][]string
}

func replayDefinitionSimulation(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, contents projectTemplateContents, input TemplateSimulationInput,
	options definitionSimulationOptions,
) (TemplateSimulationResult, error) {
	kind, exists := indexBy(contents.config.Types, func(kind Type) string { return kind.ID })[input.TypeID]
	if !exists {
		message := "请选择模板内的工作项类型"
		if options.roleDefaultBindings != nil {
			message = "请选择草稿内的工作项类型"
		}
		return TemplateSimulationResult{}, invalid("unknown_type", message)
	}
	workflow := kind.Workflow
	if workflow == nil {
		workflow = defaultWorkflow()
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
	var selection createBusinessLineSelection
	if creationErr == nil {
		selection, creationErr = resolveSpaceCreateBusinessLine(ctx, tx, tenantID, spaceID, spaceKind.BusinessLineForm, record.Values,
			createBusinessLineChoice{lineID: input.BusinessLineID, skipDefault: input.SkipBusinessLineDefault}, false)
		var failure *Error
		if errors.As(creationErr, &failure) && failure.Code == "invalid_business_line" {
			return TemplateSimulationResult{}, creationErr
		}
		record.BusinessLineID = selection.id
	}
	workflowID := selectRecordCreationWorkflowForBusinessLine(spaceKind, input.WorkflowID, record.Values, selection.routingKey)
	if creationErr == nil {
		record.inactiveRoleIDs, creationErr = effectiveInactiveRecordRoleIDs(spaceKind, input.RoleAppearanceOverrides, selection.routingKey, record.Values)
	}
	if creationErr == nil {
		creationErr = validateInactiveRoleAssignments(record.RoleAssignments, record.inactiveRoleIDs)
	}
	if creationErr == nil && options.roleDefaultBindings == nil {
		creationErr = validateCreateFormRoles(contents.definition, spaceKind, record.RoleAssignments, record.inactiveRoleIDs...)
	}
	flow, err := buildRecordFlow(definition, spaceKind, workflowID, workflow)
	if err != nil {
		return TemplateSimulationResult{}, err
	}
	flow.apply(&record, workflowID)
	record.Status = flow.InitialStatusID
	if creationErr == nil && options.roleDefaultBindings != nil {
		creationErr = applyRecordRoleDefaultsFromBindings(spaceKind, input.RoleAssignments, &record, options.roleDefaultBindings,
			selection.routingKey, selection.ancestorRoutingKeys...)
		if creationErr == nil {
			creationErr = validateCreateFormRoles(definition, spaceKind, record.RoleAssignments, record.inactiveRoleIDs...)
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
		nodeAssignees, creationErr = templateSimulationNodeAssignees(flow.NodeFlow, record, selection.routingKey, input.NodeAssignees, input.NodeAssigneeBindings)
	}
	var taskTemplateID string
	if creationErr == nil {
		taskTemplateID, creationErr = checkSimulatedTaskTemplateTargets(record, contents.config)
	}
	result := TemplateSimulationResult{DraftRevision: input.DraftRevision, TypeID: kind.ID, WorkflowID: workflowID, BusinessLineID: selection.id,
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
			err = templateSimulationNodeStep(&record, flow, fields, &nodeState, step, nodeAssignees[step.NodeID], deliverables)
			if err == nil {
				advanceTemplateSimulationDeliverableNodes(&record, flow, &nodeState, deliverables)
			}
		default:
			err = templateSimulationStatusStep(&record, fields, step, deliverables.taskBlock)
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
			mode := effectiveNodeAssigneeMode(definition)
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
	matches, defaults, _ := collectCreateRecordTaskTemplateCandidates(record, config.TaskTemplates, nil)
	template := defaults[0]
	if template == nil {
		template = defaults[1]
	}
	if len(matches) > 0 {
		best := slices.MinFunc(matches, compareTaskTemplateCreateConditions)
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
	record.Values, err = recordDefaults(input.Values, definition, kind)
	if err != nil {
		return err
	}
	return validateCreateFormFields(definition, kind, record.Values)
}

func templateSimulationIssue(err error) *ConfigurationIssue {
	var issue *Error
	if !errors.As(err, &issue) {
		return nil
	}
	return &ConfigurationIssue{Code: issue.Code, Message: issue.Message}
}

func templateSimulationStatusStep(record *Record, fields map[string]Field, step TemplateSimulationStep, taskBlock error) error {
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
	values, _, err := applyTemplateSimulationForm(record.Values, fields, step.Values, form)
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

func applyTemplateSimulationForm(before map[string]json.RawMessage, fields map[string]Field, input map[string]json.RawMessage, form *RecordTransitionForm) (values, branchValues map[string]json.RawMessage, err error) {
	values = maps.Clone(before)
	submissionOnly, err := applyRecordTransitionForm(values, fields, input, form, make(map[string]struct{}))
	if err != nil {
		return nil, nil, err
	}
	return values, recordTransitionBranchValues(values, submissionOnly), nil
}

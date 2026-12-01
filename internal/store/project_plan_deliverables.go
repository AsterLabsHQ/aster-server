package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

const (
	maxPlanDeliverableSlots              = 40
	maxPlanDeliverableGenerationValues   = 80
	maxPlanDeliverableGenerationCriteria = 10
)

type ProjectPlanDeliverables struct {
	FieldIDs  []string                           `json:"fieldIds,omitempty"`
	Relations []ProjectPlanDeliverableRelation   `json:"relations,omitempty"`
	Generate  []ProjectPlanDeliverableGeneration `json:"generate,omitempty"`
}

type ProjectPlanDeliverableRelation struct {
	RelationID string `json:"relationId"`
	Direction  string `json:"direction"`
}

type ProjectPlanDeliverableGeneration struct {
	ID                string `json:"id"`
	TargetTypeID      string `json:"targetTypeId,omitempty"`
	WorkflowID        string `json:"workflowId,omitempty"`
	Title             string `json:"title,omitempty"`
	RequireCompletion bool   `json:"requireCompletion,omitempty"`
	// Values prefill the generated work item, as a review element carries its checklist.
	Values map[string]json.RawMessage `json:"values,omitempty"`
	// Conditions on the source work item's values decide, when it is created, whether this
	// deliverable is generated. Every condition must match.
	Conditions []ProjectNodeCondition `json:"conditions,omitempty"`
	// ConclusionNodeID names the node of the deliverable's workflow whose current overall conclusion
	// is the deliverable's conclusion, so parallel or repeated reviews cannot make it ambiguous.
	ConclusionNodeID string `json:"conclusionNodeId,omitempty"`
	// RequireConclusion also gates completion on that conclusion: not_failed accepts passed or
	// neutral, passed accepts only passed.
	RequireConclusion string `json:"requireConclusion,omitempty"`
	// Authored references supply only ID, ElementKey, and Overrides. Expanded entries
	// keep ElementKey and inherit Trimmable for generation and gate history.
	ElementKey string                         `json:"elementKey,omitempty"`
	Overrides  *ProjectReviewElementOverrides `json:"overrides,omitempty"`
	Trimmable  bool                           `json:"trimmable,omitempty"`
}

const (
	PlanDeliverableConclusionNotFailed = "not_failed"
	PlanDeliverableConclusionPassed    = "passed"
)

func (entry ProjectPlanDeliverableGeneration) appliesTo(values map[string]json.RawMessage) bool {
	for _, condition := range entry.Conditions {
		if !nodeConditionMatches(condition, values) {
			return false
		}
	}
	return true
}

func invalidPlanDeliverableGenerationInputs() error {
	return invalid("invalid_project_plan_deliverable_generation",
		"自动生成交付物的预填值须使用有效字段标识和非空 JSON 值，生成条件须使用字段标识和选项 ID 或布尔值")
}

func normalizePlanDeliverableGenerationInputs(entry *ProjectPlanDeliverableGeneration) error {
	if len(entry.Values) == 0 {
		entry.Values = nil
	}
	if len(entry.Conditions) == 0 {
		entry.Conditions = nil
	}
	if len(entry.Values) > maxPlanDeliverableGenerationValues || len(entry.Conditions) > maxPlanDeliverableGenerationCriteria {
		return invalidPlanDeliverableGenerationInputs()
	}
	for id, raw := range entry.Values {
		if !configIdentifier.MatchString(id) || !json.Valid(raw) || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return invalidPlanDeliverableGenerationInputs()
		}
	}
	for i := range entry.Conditions {
		condition := &entry.Conditions[i]
		value, err := normalizeProjectDefault(condition.Equals)
		if err != nil || len(value) == 0 || !configIdentifier.MatchString(condition.FieldID) ||
			(value[0] != '"' && value[0] != 't' && value[0] != 'f') {
			return invalidPlanDeliverableGenerationInputs()
		}
		condition.Equals = value
	}
	return nil
}

// checkPlanDeliverableGenerationConditions requires each condition to name a field of the source
// type and a value that field accepts. Like a node branch, a condition cannot read a restricted
// field: whether the deliverable exists, and whether it gates the node, would reveal the value.
func checkPlanDeliverableGenerationConditions(config ProjectDefinition, source ProjectWorkItemType, entry ProjectPlanDeliverableGeneration) error {
	if len(entry.Conditions) == 0 {
		return nil
	}
	fields := projectTypeFields(config, source)
	for _, condition := range entry.Conditions {
		field, bound := fields[condition.FieldID]
		if !bound || validateRecordFieldValue(field, condition.Equals) != nil {
			return invalid("invalid_project_plan_deliverable_condition", "生成条件须引用来源工作项类型已绑定的字段及其有效取值")
		}
		if slices.ContainsFunc(source.FieldBindings, func(binding ProjectFieldBinding) bool {
			return binding.FieldID == condition.FieldID && binding.hasReadRestrictions()
		}) {
			return invalid("restricted_plan_deliverable_condition_field", "交付物生成条件不能使用读取权限受限的字段")
		}
	}
	return nil
}

// checkPlanDeliverableConclusionWorkflow requires the conclusion node to be a node of the
// deliverable's workflow that concludes, and able to give the required conclusion so the gate
// cannot block the source node forever.
func checkPlanDeliverableConclusionWorkflow(workflow ProjectWorkflow, entry ProjectPlanDeliverableGeneration) error {
	if entry.ConclusionNodeID == "" {
		return nil
	}
	if workflow.NodeFlow != nil {
		for _, node := range workflow.NodeFlow.Nodes {
			if node.ID != entry.ConclusionNodeID || node.Conclusion == nil {
				continue
			}
			for _, option := range node.Conclusion.Options {
				if planDeliverableConclusionAccepts(entry.RequireConclusion, option.Outcome) {
					return nil
				}
			}
		}
	}
	return invalid("invalid_project_plan_deliverable_conclusion",
		fmt.Sprintf("交付物「%s」的结论节点须为其流程中配置了完成结论、且能给出所要求结论的节点", entry.Title))
}

func planDeliverableConclusionAccepts(requirement, outcome string) bool {
	switch requirement {
	case PlanDeliverableConclusionPassed:
		return outcome == NodeConclusionPassed
	case PlanDeliverableConclusionNotFailed:
		return outcome == NodeConclusionPassed || outcome == NodeConclusionNeutral
	}
	return true
}

func invalidProjectPlanDeliverables() error {
	return invalid("invalid_space_plan_deliverables", "交付物须引用当前类型已绑定的可编辑字段及当前类型可用的关系方向")
}

func validPlanDeliverableRelation(port ProjectPlanDeliverableRelation) bool {
	return configIdentifier.MatchString(port.RelationID) && (port.Direction == recordLinkOutbound || port.Direction == recordLinkInbound)
}

func normalizeProjectPlanDeliverables(config **ProjectPlanDeliverables) error {
	if *config == nil {
		return nil
	}
	value := *config
	slots := len(value.FieldIDs) + len(value.Relations) + len(value.Generate)
	if slots == 0 {
		*config = nil
		return nil
	}
	if !validDefinitionIDs(value.FieldIDs, maxPlanDeliverableSlots) || slots > maxPlanDeliverableSlots {
		return invalidProjectPlanDeliverables()
	}
	seen := make(map[ProjectPlanDeliverableRelation]bool, len(value.Relations))
	for _, port := range value.Relations {
		if !validPlanDeliverableRelation(port) || seen[port] {
			return invalidProjectPlanDeliverables()
		}
		seen[port] = true
	}
	generated := make(map[string]bool, len(value.Generate))
	for i := range value.Generate {
		entry := &value.Generate[i]
		if !configIdentifier.MatchString(entry.ID) || generated[entry.ID] {
			return invalid("invalid_project_plan_deliverable_generation", "自动生成的交付物须使用唯一标识及有效的工作项类型和流程标识")
		}
		generated[entry.ID] = true
		if entry.ElementKey != "" {
			if err := normalizeProjectReviewElementReference(entry); err != nil {
				return err
			}
			continue
		}
		if entry.Overrides != nil || entry.Trimmable {
			return invalidProjectReviewElementReference()
		}
		if err := normalizePlanDeliverableGeneration(entry); err != nil {
			return err
		}
	}
	return nil
}

func normalizePlanDeliverableGeneration(entry *ProjectPlanDeliverableGeneration) error {
	if !configIdentifier.MatchString(entry.TargetTypeID) || (entry.WorkflowID != "" && !configIdentifier.MatchString(entry.WorkflowID)) {
		return invalid("invalid_project_plan_deliverable_generation", "自动生成的交付物须使用有效的工作项类型和流程标识")
	}
	title, err := normalizeTitle(entry.Title)
	if err != nil {
		return invalid("invalid_project_plan_deliverable_generation", "自动生成的交付物标题须为 1 至 200 个字符")
	}
	entry.Title = title
	if err := normalizePlanDeliverableGenerationInputs(entry); err != nil {
		return err
	}
	if entry.ConclusionNodeID != "" && (!configIdentifier.MatchString(entry.ConclusionNodeID) || entry.WorkflowID == "") {
		return invalid("invalid_project_plan_deliverable_conclusion", "交付物结论节点须使用有效节点标识，并指定交付物流程")
	}
	switch entry.RequireConclusion {
	case "":
	case PlanDeliverableConclusionNotFailed, PlanDeliverableConclusionPassed:
		if !entry.RequireCompletion || entry.ConclusionNodeID == "" {
			return invalid("invalid_project_plan_deliverable_conclusion", "要求交付物结论时须同时要求完成交付物，并指定交付物流程中的结论节点")
		}
	default:
		return invalid("invalid_project_plan_deliverable_conclusion", "交付物结论要求须为未失败或已通过")
	}
	return nil
}

func projectPlanDeliverableMayRequireCompletion(entry ProjectPlanDeliverableGeneration) bool {
	if entry.ElementKey != "" && entry.TargetTypeID == "" {
		return entry.Overrides == nil || entry.Overrides.RequireCompletion == nil || *entry.Overrides.RequireCompletion
	}
	return entry.RequireCompletion
}

func validateProjectPlanDeliverables(config *ProjectPlanDeliverables, typeID string, bindings map[string]bool,
	fields map[string]ProjectField, relations map[string]Relation) error {
	if config == nil {
		return nil
	}
	for _, id := range config.FieldIDs {
		if !bindings[id] || fields[id].ID == "" || fields[id].Kind == formulaFieldKind {
			return invalidProjectPlanDeliverables()
		}
	}
	for _, port := range config.Relations {
		if !planDeliverableRelationApplies(port, relations[port.RelationID], typeID) {
			return invalidProjectPlanDeliverables()
		}
	}
	return nil
}

func planDeliverableRelationApplies(port ProjectPlanDeliverableRelation, relation Relation, typeID string) bool {
	return relation.ID != "" && ((port.Direction == recordLinkOutbound && relation.SourceTypeID == typeID) ||
		(port.Direction == recordLinkInbound && relation.TargetTypeID == typeID))
}

func visitProjectPlanDeliverableGenerationIssues(config ProjectDefinition, types map[string]ProjectWorkItemType,
	workflows map[string]ProjectWorkflow, visit projectPublicationIssueVisitor) bool {
	type edge struct {
		targetID string
		location TemplatePublicationLocation
	}
	edges := make(map[string][]edge)
	fields := indexBy(config.Fields, func(field ProjectField) string { return field.ID })
	creationFieldsValid := make(map[string]bool)
	check := func(sourceID string, plan *ProjectPlanDeliverables, location TemplatePublicationLocation) bool {
		if plan == nil {
			return false
		}
		for _, entry := range plan.Generate {
			target := types[entry.TargetTypeID]
			if target.ID == "" || target.Disabled || target.IsTask {
				if visit(invalid("invalid_project_plan_deliverable_target", "自动交付物须选择已启用且非子任务的工作项类型"), location) {
					return true
				}
				continue
			}
			if entry.WorkflowID != "" && (workflows[entry.WorkflowID].ID == "" || !slices.Contains(target.WorkflowIDs, entry.WorkflowID)) {
				if visit(invalid("invalid_project_plan_deliverable_workflow", "自动交付物的流程须已绑定到目标工作项类型"), location) {
					return true
				}
				continue
			}
			if err := checkPlanDeliverableConclusionWorkflow(workflows[entry.WorkflowID], entry); err != nil {
				if visit(err, projectPublicationItem(location, entry.ID, entry.Title)) {
					return true
				}
				continue
			}
			if sourceID != "" {
				if err := checkPlanDeliverableGenerationConditions(config, types[sourceID], entry); err != nil {
					if visit(err, projectPublicationItem(location, entry.ID, entry.Title)) {
						return true
					}
					continue
				}
			} else if (entry.ElementKey != "" || location.Section == "nodeResources") && slices.ContainsFunc(entry.Conditions, func(condition ProjectNodeCondition) bool {
				field := fields[condition.FieldID]
				return field.ID == "" || validateRecordFieldValue(field.asProjectField(false), condition.Equals) != nil
			}) {
				if visit(invalid("invalid_project_plan_deliverable_condition", "生成条件须引用已定义字段及其有效取值"), location) {
					return true
				}
				continue
			}
			if len(entry.Values) > 0 {
				values, err := recordDefaults(entry.Values, config, target)
				if err != nil {
					err = invalid("invalid_project_plan_deliverable_values",
						fmt.Sprintf("自动生成交付物「%s」的预填值须使用目标类型「%s」已绑定字段的有效取值", entry.Title, target.Name))
					if visit(err, projectPublicationItem(location, entry.ID, entry.Title)) {
						return true
					}
					continue
				}
				if err := validateCreateFormFields(config, target, values); err != nil {
					err = invalid("project_plan_deliverable_create_fields_required",
						fmt.Sprintf("自动生成交付物「%s」需要目标类型「%s」为创建必填字段提供默认值", entry.Title, target.Name))
					if visit(err, projectPublicationItem(location, entry.ID, entry.Title)) {
						return true
					}
					continue
				}
			}
			fieldsValid, checked := len(entry.Values) > 0, len(entry.Values) > 0
			if !checked {
				fieldsValid, checked = creationFieldsValid[target.ID]
			}
			if !checked {
				values, err := recordDefaults(nil, config, target)
				if err == nil {
					err = validateCreateFormFields(config, target, values)
				}
				fieldsValid = err == nil
				creationFieldsValid[target.ID] = fieldsValid
			}
			if !fieldsValid {
				bindingLocation := location
				if location.ItemID == "" {
					bindingLocation = projectPublicationItem(location, entry.ID, entry.Title)
				}
				err := invalid("project_plan_deliverable_create_fields_required",
					fmt.Sprintf("自动生成交付物「%s」需要目标类型「%s」为创建必填字段提供默认值", entry.Title, target.Name))
				if visit(err, bindingLocation) {
					return true
				}
			}
			if sourceID != "" {
				edges[sourceID] = append(edges[sourceID], edge{target.ID, location})
			}
		}
		return false
	}
	for _, element := range config.ReviewElements {
		location := TemplatePublicationLocation{Section: "reviewElements", ID: element.Key, Name: element.Title}
		plan := ProjectPlanDeliverables{Generate: []ProjectPlanDeliverableGeneration{element.generation(element.Key)}}
		if check("", &plan, location) {
			return true
		}
	}
	for _, resource := range config.NodeResources {
		location := TemplatePublicationLocation{Section: "nodeResources", ID: resource.ID, Name: resource.Name}
		if check("", resource.PlanDeliverables, location) {
			return true
		}
	}
	attached := make(map[string]bool)
	for _, kind := range config.Types {
		location := TemplatePublicationLocation{Section: "types", ID: kind.ID, Name: kind.Name}
		if check(kind.ID, kind.PlanDeliverables, location) {
			return true
		}
		for _, id := range kind.WorkflowIDs {
			attached[id] = true
			workflow := workflows[id]
			if workflow.NodeFlow == nil {
				continue
			}
			location := TemplatePublicationLocation{Section: "workflows", ID: id, Name: workflow.Name,
				WorkItemTypeID: kind.ID, WorkItemTypeName: kind.Name}
			count := planDeliverableGenerationCount(kind.PlanDeliverables)
			for _, node := range workflow.NodeFlow.Nodes {
				count += planDeliverableGenerationCount(node.PlanDeliverables)
				if check(kind.ID, node.PlanDeliverables, projectPublicationItem(location, node.ID, node.Name)) {
					return true
				}
			}
			if count > maxPlanDeliverableSlots && visit(invalid("project_plan_deliverable_generation_limit", "同一工作项及其流程节点最多可直接生成 40 个交付物"), location) {
				return true
			}
		}
	}
	for _, workflow := range config.Workflows {
		if attached[workflow.ID] || workflow.NodeFlow == nil {
			continue
		}
		location := TemplatePublicationLocation{Section: "workflows", ID: workflow.ID, Name: workflow.Name}
		for _, node := range workflow.NodeFlow.Nodes {
			if check("", node.PlanDeliverables, projectPublicationItem(location, node.ID, node.Name)) {
				return true
			}
		}
	}
	if len(edges) == 0 {
		return false
	}

	const (
		visiting = 1
		visited  = 2
	)
	state := make(map[string]int, len(types))
	var visitType func(string) bool
	visitType = func(id string) bool {
		state[id] = visiting
		for _, entry := range edges[id] {
			switch state[entry.targetID] {
			case visiting:
				if visit(invalid("project_plan_deliverable_generation_cycle", "自动交付物的工作项类型引用形成循环，请调整生成配置"), entry.location) {
					return true
				}
			case visited:
			default:
				if visitType(entry.targetID) {
					return true
				}
			}
		}
		state[id] = visited
		return false
	}
	for _, kind := range config.Types {
		if state[kind.ID] == 0 && visitType(kind.ID) {
			return true
		}
	}
	return false
}

func planDeliverableGenerationCount(plan *ProjectPlanDeliverables) int {
	if plan == nil {
		return 0
	}
	return len(plan.Generate)
}

func rewriteProjectPlanDeliverables(config *ProjectPlanDeliverables, rewrite func(kind, id string) string) *ProjectPlanDeliverables {
	if config == nil {
		return nil
	}
	value := ProjectPlanDeliverables{
		FieldIDs:  rewriteProjectImportReferences(config.FieldIDs, projectDefinitionField, rewrite),
		Relations: slices.Clone(config.Relations),
		Generate:  slices.Clone(config.Generate),
	}
	for i := range value.Relations {
		value.Relations[i].RelationID = rewrite(projectDefinitionRelation, value.Relations[i].RelationID)
	}
	for i := range value.Generate {
		entry := &value.Generate[i]
		if entry.ElementKey != "" {
			entry.ElementKey = rewrite(projectDefinitionReviewElement, entry.ElementKey)
			if entry.Overrides != nil {
				overrides := *entry.Overrides
				if overrides.Conditions != nil {
					conditions := rewritePlanDeliverableConditions(*overrides.Conditions, rewrite)
					overrides.Conditions = &conditions
				}
				if overrides.RequireCompletion != nil {
					completion := *overrides.RequireCompletion
					overrides.RequireCompletion = &completion
				}
				entry.Overrides = &overrides
			}
			continue
		}
		*entry = rewriteProjectPlanDeliverableGeneration(*entry, rewrite)
	}
	return &value
}

func rewriteProjectPlanDeliverableGeneration(entry ProjectPlanDeliverableGeneration, rewrite func(kind, id string) string) ProjectPlanDeliverableGeneration {
	entry.TargetTypeID = rewrite(projectDefinitionType, entry.TargetTypeID)
	if entry.WorkflowID != "" {
		entry.WorkflowID = rewrite(projectDefinitionWorkflow, entry.WorkflowID)
	}
	if entry.Values != nil {
		values := make(map[string]json.RawMessage, len(entry.Values))
		// Sorted keys keep the collected import dependencies in a stable order.
		for _, id := range slices.Sorted(maps.Keys(entry.Values)) {
			values[rewrite(projectDefinitionField, id)] = slices.Clone(entry.Values[id])
		}
		entry.Values = values
	}
	entry.Conditions = rewritePlanDeliverableConditions(entry.Conditions, rewrite)
	return entry
}

func rewritePlanDeliverableConditions(conditions []ProjectNodeCondition, rewrite func(kind, id string) string) []ProjectNodeCondition {
	result := slices.Clone(conditions)
	for i := range result {
		result[i].FieldID = rewrite(projectDefinitionField, result[i].FieldID)
		result[i].Equals = slices.Clone(result[i].Equals)
	}
	return result
}

package configengine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const (
	MaxPlanDeliverableSlots              = 40
	MaxPlanDeliverableGenerationValues   = 80
	MaxPlanDeliverableGenerationCriteria = 10
	MaxProjectReviewElements             = 160

	PlanDeliverableConclusionNotFailed = "not_failed"
	PlanDeliverableConclusionPassed    = "passed"
)

func PlanDeliverableGenerationAppliesTo(entry ProjectPlanDeliverableGeneration, values map[string]json.RawMessage) bool {
	for _, condition := range entry.Conditions {
		if !workitemmodel.NodeConditionMatches(condition, values) {
			return false
		}
	}
	return true
}

func invalidPlanDeliverableGenerationInputs() error {
	return invalid("invalid_project_plan_deliverable_generation",
		"自动生成交付物的预填值须使用有效字段标识和非空 JSON 值，生成条件须使用字段标识和选项 ID 或布尔值")
}

func NormalizePlanDeliverableGenerationInputs(entry *ProjectPlanDeliverableGeneration) error {
	if len(entry.Values) == 0 {
		entry.Values = nil
	}
	if len(entry.Conditions) == 0 {
		entry.Conditions = nil
	}
	if len(entry.Values) > MaxPlanDeliverableGenerationValues || len(entry.Conditions) > MaxPlanDeliverableGenerationCriteria {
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

func checkPlanDeliverableGenerationConditions(config ProjectDefinition, source ProjectWorkItemType, entry ProjectPlanDeliverableGeneration) error {
	if len(entry.Conditions) == 0 {
		return nil
	}
	fields := workitemmodel.ProjectTypeFields(config, source)
	for _, condition := range entry.Conditions {
		field, bound := fields[condition.FieldID]
		if !bound || validateRecordField(field, condition.Equals) != nil {
			return invalid("invalid_project_plan_deliverable_condition", "生成条件须引用来源工作项类型已绑定的字段及其有效取值")
		}
		if slices.ContainsFunc(source.FieldBindings, func(binding ProjectFieldBinding) bool {
			return binding.FieldID == condition.FieldID && binding.HasReadRestrictions()
		}) {
			return invalid("restricted_plan_deliverable_condition_field", "交付物生成条件不能使用读取权限受限的字段")
		}
	}
	return nil
}

func CheckPlanDeliverableConclusionWorkflow(workflow ProjectWorkflow, entry ProjectPlanDeliverableGeneration) error {
	if entry.ConclusionNodeID == "" {
		return nil
	}
	if workflow.NodeFlow != nil {
		for _, node := range workflow.NodeFlow.Nodes {
			if node.ID != entry.ConclusionNodeID || node.Conclusion == nil {
				continue
			}
			for _, option := range node.Conclusion.Options {
				if PlanDeliverableConclusionAccepts(entry.RequireConclusion, option.Outcome) {
					return nil
				}
			}
		}
	}
	return invalid("invalid_project_plan_deliverable_conclusion",
		fmt.Sprintf("交付物「%s」的结论节点须为其流程中配置了完成结论、且能给出所要求结论的节点", entry.Title))
}

func PlanDeliverableConclusionAccepts(requirement, outcome string) bool {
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
	return configIdentifier.MatchString(port.RelationID) && (port.Direction == RecordLinkOutbound || port.Direction == RecordLinkInbound)
}

func NormalizeProjectPlanDeliverables(config **ProjectPlanDeliverables) error {
	if *config == nil {
		return nil
	}
	value := *config
	slots := len(value.FieldIDs) + len(value.Relations) + len(value.Generate)
	if slots == 0 {
		*config = nil
		return nil
	}
	if !validDefinitionIDs(value.FieldIDs, MaxPlanDeliverableSlots) || slots > MaxPlanDeliverableSlots {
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
	title, err := normalizeRecordTitle(entry.Title)
	if err != nil {
		return invalid("invalid_project_plan_deliverable_generation", "自动生成的交付物标题须为 1 至 200 个字符")
	}
	entry.Title = title
	if err := NormalizePlanDeliverableGenerationInputs(entry); err != nil {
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

func ValidateProjectPlanDeliverables(config *ProjectPlanDeliverables, typeID string, bindings map[string]bool,
	fields map[string]ProjectField, relations map[string]Relation) error {
	if config == nil {
		return nil
	}
	for _, id := range config.FieldIDs {
		if !bindings[id] || fields[id].ID == "" || fields[id].Kind == FormulaFieldKind {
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
	return relation.ID != "" && ((port.Direction == RecordLinkOutbound && relation.SourceTypeID == typeID) ||
		(port.Direction == RecordLinkInbound && relation.TargetTypeID == typeID))
}

func VisitProjectPlanDeliverableGenerationIssues(config ProjectDefinition, types map[string]ProjectWorkItemType,
	workflows map[string]ProjectWorkflow, visit ProjectPublicationIssueVisitor) bool {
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
			if err := CheckPlanDeliverableConclusionWorkflow(workflows[entry.WorkflowID], entry); err != nil {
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
				return field.ID == "" || validateRecordField(field.AsProjectField(false), condition.Equals) != nil
			}) {
				if visit(invalid("invalid_project_plan_deliverable_condition", "生成条件须引用已定义字段及其有效取值"), location) {
					return true
				}
				continue
			}
			if len(entry.Values) > 0 {
				values, err := workitemmodel.RecordDefaults(entry.Values, config, target)
				if err != nil {
					if !errs.HasCode(err, "field_option_disabled") && !errs.HasCode(err, "field_option_has_children") {
						err = invalid("invalid_project_plan_deliverable_values",
							fmt.Sprintf("自动生成交付物「%s」的预填值须使用目标类型「%s」已绑定字段的有效取值", entry.Title, target.Name))
					}
					if visit(err, projectPublicationItem(location, entry.ID, entry.Title)) {
						return true
					}
					continue
				}
				if err := ValidateCreateFormFields(config, target, values); err != nil {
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
				values, err := workitemmodel.RecordDefaults(nil, config, target)
				if err == nil {
					err = ValidateCreateFormFields(config, target, values)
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
		plan := ProjectPlanDeliverables{Generate: []ProjectPlanDeliverableGeneration{element.Generation(element.Key)}}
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
			if count > MaxPlanDeliverableSlots && visit(invalid("project_plan_deliverable_generation_limit", "同一工作项及其流程节点最多可直接生成 40 个交付物"), location) {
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

func RewriteProjectPlanDeliverables(config *ProjectPlanDeliverables, rewrite func(kind, id string) string) *ProjectPlanDeliverables {
	if config == nil {
		return nil
	}
	value := ProjectPlanDeliverables{
		FieldIDs:  RewriteProjectImportReferences(config.FieldIDs, ProjectDefinitionField, rewrite),
		Relations: slices.Clone(config.Relations),
		Generate:  slices.Clone(config.Generate),
	}
	for i := range value.Relations {
		value.Relations[i].RelationID = rewrite(ProjectDefinitionRelation, value.Relations[i].RelationID)
	}
	for i := range value.Generate {
		entry := &value.Generate[i]
		if entry.ElementKey != "" {
			entry.ElementKey = rewrite(ProjectDefinitionReviewElement, entry.ElementKey)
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
	entry.TargetTypeID = rewrite(ProjectDefinitionType, entry.TargetTypeID)
	if entry.WorkflowID != "" {
		entry.WorkflowID = rewrite(ProjectDefinitionWorkflow, entry.WorkflowID)
	}
	if entry.Values != nil {
		values := make(map[string]json.RawMessage, len(entry.Values))
		for _, id := range slices.Sorted(maps.Keys(entry.Values)) {
			values[rewrite(ProjectDefinitionField, id)] = slices.Clone(entry.Values[id])
		}
		entry.Values = values
	}
	entry.Conditions = rewritePlanDeliverableConditions(entry.Conditions, rewrite)
	return entry
}

func rewritePlanDeliverableConditions(conditions []ProjectNodeCondition, rewrite func(kind, id string) string) []ProjectNodeCondition {
	result := slices.Clone(conditions)
	for i := range result {
		result[i].FieldID = rewrite(ProjectDefinitionField, result[i].FieldID)
		result[i].Equals = slices.Clone(result[i].Equals)
	}
	return result
}

func reviewElementDefinition(entry ProjectPlanDeliverableGeneration) ProjectReviewElementDefinition {
	return ProjectReviewElementDefinition{
		Key: entry.ElementKey, TargetTypeID: entry.TargetTypeID, WorkflowID: entry.WorkflowID, Title: entry.Title,
		RequireCompletion: entry.RequireCompletion, Values: entry.Values, Conditions: entry.Conditions,
		ConclusionNodeID: entry.ConclusionNodeID, RequireConclusion: entry.RequireConclusion, Trimmable: entry.Trimmable,
	}
}

func NormalizeProjectReviewElements(elements []ProjectReviewElementDefinition) error {
	if len(elements) > MaxProjectReviewElements {
		return invalid("project_definition_limit", "共享评审要素库最多配置 160 个要素")
	}
	seen := make(map[string]bool, len(elements))
	for i, element := range elements {
		if !configIdentifier.MatchString(element.Key) || seen[element.Key] {
			return invalid("invalid_review_element_definition", "共享评审要素须使用唯一且有效的键")
		}
		entry := element.Generation(element.Key)
		if err := normalizePlanDeliverableGeneration(&entry); err != nil {
			return err
		}
		elements[i] = reviewElementDefinition(entry)
		seen[element.Key] = true
	}
	return nil
}

func invalidProjectReviewElementReference() error {
	return invalid("invalid_review_element_reference", "共享评审要素引用只允许提供交付物标识、要素键、覆盖条件和是否必须完成")
}

func normalizeProjectReviewElementReference(entry *ProjectPlanDeliverableGeneration) error {
	if !configIdentifier.MatchString(entry.ElementKey) || entry.TargetTypeID != "" || entry.WorkflowID != "" || entry.Title != "" ||
		entry.RequireCompletion || entry.Values != nil || entry.Conditions != nil || entry.ConclusionNodeID != "" || entry.RequireConclusion != "" || entry.Trimmable {
		return invalidProjectReviewElementReference()
	}
	if entry.Overrides == nil {
		return nil
	}
	if conditions := entry.Overrides.Conditions; conditions != nil {
		value := ProjectPlanDeliverableGeneration{Conditions: *conditions}
		if err := NormalizePlanDeliverableGenerationInputs(&value); err != nil {
			return err
		}
		*conditions = sliceOrEmpty(value.Conditions)
		return nil
	}
	if entry.Overrides.RequireCompletion == nil {
		entry.Overrides = nil
	}
	return nil
}

func RewriteProjectReviewElement(element ProjectReviewElementDefinition, rewrite func(kind, id string) string) ProjectReviewElementDefinition {
	return reviewElementDefinition(rewriteProjectPlanDeliverableGeneration(element.Generation(element.Key), rewrite))
}

func ExpandProjectReviewElements(config ProjectDefinition) (ProjectDefinition, error) {
	var first error
	expanded, _ := VisitProjectReviewElementExpansion(config, func(err error, _ TemplatePublicationLocation) bool {
		first = err
		return true
	})
	return expanded, first
}

func VisitProjectReviewElementExpansion(config ProjectDefinition, visit ProjectPublicationIssueVisitor) (ProjectDefinition, bool) {
	resources := indexBy(config.NodeResources, func(resource ProjectNodeResource) string { return resource.ID })
	elements := indexBy(config.ReviewElements, func(element ProjectReviewElementDefinition) string { return element.Key })
	var affected []TemplatePublicationLocation
	missingElems := make(map[TemplatePublicationLocation][]string)
	needsExpansion := false
	collectMissing := func(plan *ProjectPlanDeliverables, location TemplatePublicationLocation) {
		if plan == nil {
			return
		}
		for _, entry := range plan.Generate {
			if entry.ElementKey == "" {
				continue
			}
			needsExpansion = true
			if elements[entry.ElementKey].Key == "" {
				keys := missingElems[location]
				if len(keys) == 0 {
					affected = append(affected, location)
				}
				if !slices.Contains(keys, entry.ElementKey) {
					missingElems[location] = append(keys, entry.ElementKey)
				}
			}
		}
	}
	for _, resource := range config.NodeResources {
		needsExpansion = needsExpansion || resource.PlanDeliverables != nil
		collectMissing(resource.PlanDeliverables, TemplatePublicationLocation{Section: "nodeResources", ID: resource.ID, Name: resource.Name})
	}
	for _, workflow := range config.Workflows {
		if workflow.NodeFlow == nil {
			continue
		}
		location := TemplatePublicationLocation{Section: "workflows", ID: workflow.ID, Name: workflow.Name}
		for _, node := range workflow.NodeFlow.Nodes {
			nodeLocation := projectPublicationItem(location, node.ID, node.Name)
			collectMissing(node.PlanDeliverables, nodeLocation)
			collectMissing(resources[node.ResourceID].PlanDeliverables, nodeLocation)
		}
	}
	if len(affected) > 0 {
		reportMissingProjectReviewElements(affected, missingElems, visit)
		return config, false
	}
	if !needsExpansion {
		return config, true
	}
	result := config
	result.NodeResources = slices.Clone(config.NodeResources)
	result.Workflows = slices.Clone(config.Workflows)
	valid := true
	for i := range result.NodeResources {
		resource := &result.NodeResources[i]
		plan, err := ExpandProjectReviewElementPlan(nil, resource.PlanDeliverables, elements)
		if err != nil {
			valid = false
			if visit(err, TemplatePublicationLocation{Section: "nodeResources", ID: resource.ID, Name: resource.Name}) {
				return config, false
			}
		}
		resource.PlanDeliverables = plan
	}
	for i := range result.Workflows {
		workflow := &result.Workflows[i]
		if workflow.NodeFlow == nil {
			continue
		}
		flow := *workflow.NodeFlow
		flow.Nodes = slices.Clone(flow.Nodes)
		location := TemplatePublicationLocation{Section: "workflows", ID: workflow.ID, Name: workflow.Name}
		for j := range flow.Nodes {
			node := &flow.Nodes[j]
			plan, err := ExpandProjectReviewElementPlan(node.PlanDeliverables, resources[node.ResourceID].PlanDeliverables, elements)
			if err != nil {
				valid = false
				if visit(err, projectPublicationItem(location, node.ID, node.Name)) {
					return config, false
				}
			}
			node.PlanDeliverables = plan
		}
		workflow.NodeFlow = &flow
	}
	return result, valid
}

func reportMissingProjectReviewElements(affected []TemplatePublicationLocation, missingElems map[TemplatePublicationLocation][]string, visit ProjectPublicationIssueVisitor) {
	const summaryLimit = 12
	for i, location := range affected {
		keys := missingElems[location]
		message := "配置引用了已删除或尚未定义的评审要素：" + strings.Join(keys[:min(summaryLimit, len(keys))], "、")
		if len(keys) > summaryLimit {
			message += fmt.Sprintf("（共 %d 个要素）", len(keys))
		}
		if i == 0 {
			paths := make([]string, 0, min(summaryLimit, len(affected)))
			for _, item := range affected[:min(summaryLimit, len(affected))] {
				path := item.ID
				if item.ItemID != "" {
					path += "/" + item.ItemID
				}
				paths = append(paths, path)
			}
			message += fmt.Sprintf("。涉及 %d 处配置：%s", len(affected), strings.Join(paths, "、"))
		}
		if visit(invalid("review_element_referenced", message), location) {
			return
		}
	}
}

func ExpandProjectReviewElementPlan(plan, resourcePlan *ProjectPlanDeliverables, elements map[string]ProjectReviewElementDefinition) (*ProjectPlanDeliverables, error) {
	if resourcePlan == nil && (plan == nil || !slices.ContainsFunc(plan.Generate, func(entry ProjectPlanDeliverableGeneration) bool {
		return entry.ElementKey != ""
	})) {
		return plan, nil
	}
	var result ProjectPlanDeliverables
	if plan != nil {
		result = *plan
		result.Generate = nil
	}
	if resourcePlan != nil {
		result.Generate = slices.Clone(resourcePlan.Generate)
	}
	if plan != nil {
		result.Generate = append(result.Generate, plan.Generate...)
	}
	if len(result.FieldIDs)+len(result.Relations)+len(result.Generate) > MaxPlanDeliverableSlots {
		return nil, invalidProjectPlanDeliverables()
	}
	ids := make(map[string]bool, len(result.Generate))
	keys := make(map[string]bool, len(result.Generate))
	for i, authored := range result.Generate {
		if ids[authored.ID] {
			return nil, invalid("invalid_project_plan_deliverable_generation", "同一流程节点或资源上的生成交付物须使用唯一标识")
		}
		ids[authored.ID] = true
		if authored.ElementKey == "" {
			continue
		}
		if keys[authored.ElementKey] {
			return nil, invalid("duplicate_review_element_reference", "同一流程节点或资源不能多次引用同一个共享评审要素")
		}
		keys[authored.ElementKey] = true
		entry := elements[authored.ElementKey].Generation(authored.ID)
		if overrides := authored.Overrides; overrides != nil {
			if overrides.Conditions != nil {
				entry.Conditions = *overrides.Conditions
			}
			if overrides.RequireCompletion != nil {
				entry.RequireCompletion = *overrides.RequireCompletion
			}
		}
		entry.Conditions = slices.Clone(entry.Conditions)
		if err := normalizePlanDeliverableGeneration(&entry); err != nil {
			return nil, err
		}
		result.Generate[i] = entry
	}
	return &result, nil
}

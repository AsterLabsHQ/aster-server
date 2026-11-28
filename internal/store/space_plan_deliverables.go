package store

import (
	"fmt"
	"slices"
)

const maxPlanDeliverableSlots = 40

type SpacePlanDeliverables struct {
	FieldIDs  []string                         `json:"fieldIds,omitempty"`
	Relations []SpacePlanDeliverableRelation   `json:"relations,omitempty"`
	Generate  []SpacePlanDeliverableGeneration `json:"generate,omitempty"`
}

type SpacePlanDeliverableRelation struct {
	RelationID string `json:"relationId"`
	Direction  string `json:"direction"`
}

type SpacePlanDeliverableGeneration struct {
	ID                string `json:"id"`
	TargetTypeID      string `json:"targetTypeId"`
	WorkflowID        string `json:"workflowId,omitempty"`
	Title             string `json:"title"`
	RequireCompletion bool   `json:"requireCompletion,omitempty"`
}

func invalidSpacePlanDeliverables() error {
	return invalid("invalid_space_plan_deliverables", "交付物须引用当前类型已绑定的可编辑字段及当前类型可用的关系方向")
}

func validPlanDeliverableRelation(port SpacePlanDeliverableRelation) bool {
	return configIdentifier.MatchString(port.RelationID) && (port.Direction == recordLinkOutbound || port.Direction == recordLinkInbound)
}

func normalizeSpacePlanDeliverables(config **SpacePlanDeliverables) error {
	if *config == nil {
		return nil
	}
	value := *config
	slots := len(value.FieldIDs) + len(value.Relations) + len(value.Generate)
	if slots == 0 {
		*config = nil
		return nil
	}
	if !validSpaceIDs(value.FieldIDs, maxPlanDeliverableSlots) || slots > maxPlanDeliverableSlots {
		return invalidSpacePlanDeliverables()
	}
	seen := make(map[SpacePlanDeliverableRelation]bool, len(value.Relations))
	for _, port := range value.Relations {
		if !validPlanDeliverableRelation(port) || seen[port] {
			return invalidSpacePlanDeliverables()
		}
		seen[port] = true
	}
	generated := make(map[string]bool, len(value.Generate))
	for i := range value.Generate {
		entry := &value.Generate[i]
		if !configIdentifier.MatchString(entry.ID) || generated[entry.ID] || !configIdentifier.MatchString(entry.TargetTypeID) ||
			(entry.WorkflowID != "" && !configIdentifier.MatchString(entry.WorkflowID)) {
			return invalid("invalid_space_plan_deliverable_generation", "自动生成的交付物须使用唯一标识及有效的工作项类型和流程标识")
		}
		title, err := normalizeTitle(entry.Title)
		if err != nil {
			return invalid("invalid_space_plan_deliverable_generation", "自动生成的交付物标题须为 1 至 200 个字符")
		}
		entry.Title = title
		generated[entry.ID] = true
	}
	return nil
}

func validateSpacePlanDeliverables(config *SpacePlanDeliverables, typeID string, bindings map[string]bool,
	fields map[string]SpaceField, relations map[string]Relation) error {
	if config == nil {
		return nil
	}
	for _, id := range config.FieldIDs {
		if !bindings[id] || fields[id].ID == "" || fields[id].Kind == formulaFieldKind {
			return invalidSpacePlanDeliverables()
		}
	}
	for _, port := range config.Relations {
		if !planDeliverableRelationApplies(port, relations[port.RelationID], typeID) {
			return invalidSpacePlanDeliverables()
		}
	}
	return nil
}

func planDeliverableRelationApplies(port SpacePlanDeliverableRelation, relation Relation, typeID string) bool {
	return relation.ID != "" && ((port.Direction == recordLinkOutbound && relation.SourceTypeID == typeID) ||
		(port.Direction == recordLinkInbound && relation.TargetTypeID == typeID))
}

func visitSpacePlanDeliverableGenerationIssues(config SpaceConfiguration, types map[string]SpaceType,
	workflows map[string]SpaceWorkflow, visit spacePublicationIssueVisitor) bool {
	type edge struct {
		targetID string
		location TemplatePublicationLocation
	}
	edges := make(map[string][]edge)
	creationFieldsValid := make(map[string]bool)
	check := func(sourceID string, plan *SpacePlanDeliverables, location TemplatePublicationLocation) bool {
		if plan == nil {
			return false
		}
		for _, entry := range plan.Generate {
			target := types[entry.TargetTypeID]
			if target.ID == "" || target.Disabled || target.IsTask {
				if visit(invalid("invalid_space_plan_deliverable_target", "自动交付物须选择已启用且非子任务的工作项类型"), location) {
					return true
				}
				continue
			}
			if entry.WorkflowID != "" && (workflows[entry.WorkflowID].ID == "" || !slices.Contains(target.WorkflowIDs, entry.WorkflowID)) {
				if visit(invalid("invalid_space_plan_deliverable_workflow", "自动交付物的流程须已绑定到目标工作项类型"), location) {
					return true
				}
				continue
			}
			fieldsValid, checked := creationFieldsValid[target.ID]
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
					bindingLocation = spacePublicationItem(location, entry.ID, entry.Title)
				}
				err := invalid("space_plan_deliverable_create_fields_required",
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
				if check(kind.ID, node.PlanDeliverables, spacePublicationItem(location, node.ID, node.Name)) {
					return true
				}
			}
			if count > maxPlanDeliverableSlots && visit(invalid("space_plan_deliverable_generation_limit", "同一工作项及其流程节点最多可直接生成 40 个交付物"), location) {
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
			if check("", node.PlanDeliverables, spacePublicationItem(location, node.ID, node.Name)) {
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
				if visit(invalid("space_plan_deliverable_generation_cycle", "自动交付物的工作项类型引用形成循环，请调整生成配置"), entry.location) {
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

func planDeliverableGenerationCount(plan *SpacePlanDeliverables) int {
	if plan == nil {
		return 0
	}
	return len(plan.Generate)
}

func rewriteSpacePlanDeliverables(config *SpacePlanDeliverables, rewrite func(kind, id string) string) *SpacePlanDeliverables {
	if config == nil {
		return nil
	}
	value := SpacePlanDeliverables{
		FieldIDs:  rewriteSpaceImportReferences(config.FieldIDs, spaceDefinitionField, rewrite),
		Relations: slices.Clone(config.Relations),
		Generate:  slices.Clone(config.Generate),
	}
	for i := range value.Relations {
		value.Relations[i].RelationID = rewrite(spaceDefinitionRelation, value.Relations[i].RelationID)
	}
	for i := range value.Generate {
		entry := &value.Generate[i]
		entry.TargetTypeID = rewrite(spaceDefinitionType, entry.TargetTypeID)
		if entry.WorkflowID != "" {
			entry.WorkflowID = rewrite(spaceDefinitionWorkflow, entry.WorkflowID)
		}
	}
	return &value
}

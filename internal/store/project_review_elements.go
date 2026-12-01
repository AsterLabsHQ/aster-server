package store

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const maxProjectReviewElements = 160

type ProjectReviewElementDefinition struct {
	Key               string                     `json:"key"`
	TargetTypeID      string                     `json:"targetTypeId"`
	WorkflowID        string                     `json:"workflowId,omitempty"`
	Title             string                     `json:"title"`
	RequireCompletion bool                       `json:"requireCompletion,omitempty"`
	Values            map[string]json.RawMessage `json:"values,omitempty"`
	Conditions        []ProjectNodeCondition     `json:"conditions,omitempty"`
	ConclusionNodeID  string                     `json:"conclusionNodeId,omitempty"`
	RequireConclusion string                     `json:"requireConclusion,omitempty"`
	Trimmable         bool                       `json:"trimmable,omitempty"`
}

type ProjectReviewElementOverrides struct {
	Conditions        *[]ProjectNodeCondition `json:"conditions,omitempty"`
	RequireCompletion *bool                   `json:"requireCompletion,omitempty"`
}

func (element ProjectReviewElementDefinition) generation(id string) ProjectPlanDeliverableGeneration {
	return ProjectPlanDeliverableGeneration{
		ID: id, ElementKey: element.Key, TargetTypeID: element.TargetTypeID, WorkflowID: element.WorkflowID, Title: element.Title,
		RequireCompletion: element.RequireCompletion, Values: element.Values, Conditions: element.Conditions,
		ConclusionNodeID: element.ConclusionNodeID, RequireConclusion: element.RequireConclusion, Trimmable: element.Trimmable,
	}
}

func reviewElementDefinition(entry ProjectPlanDeliverableGeneration) ProjectReviewElementDefinition {
	return ProjectReviewElementDefinition{
		Key: entry.ElementKey, TargetTypeID: entry.TargetTypeID, WorkflowID: entry.WorkflowID, Title: entry.Title,
		RequireCompletion: entry.RequireCompletion, Values: entry.Values, Conditions: entry.Conditions,
		ConclusionNodeID: entry.ConclusionNodeID, RequireConclusion: entry.RequireConclusion, Trimmable: entry.Trimmable,
	}
}

func normalizeProjectReviewElements(elements []ProjectReviewElementDefinition) error {
	if len(elements) > maxProjectReviewElements {
		return invalid("project_definition_limit", "共享评审要素库最多配置 160 个要素")
	}
	seen := make(map[string]bool, len(elements))
	for i, element := range elements {
		if !configIdentifier.MatchString(element.Key) || seen[element.Key] {
			return invalid("invalid_review_element_definition", "共享评审要素须使用唯一且有效的键")
		}
		entry := element.generation(element.Key)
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
		if err := normalizePlanDeliverableGenerationInputs(&value); err != nil {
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

func rewriteProjectReviewElement(element ProjectReviewElementDefinition, rewrite func(kind, id string) string) ProjectReviewElementDefinition {
	return reviewElementDefinition(rewriteProjectPlanDeliverableGeneration(element.generation(element.Key), rewrite))
}

// expandProjectReviewElements compiles authored plans without changing the draft or
// its release. A node's own generation entries follow those from its linked resource.
func expandProjectReviewElements(config ProjectDefinition) (ProjectDefinition, error) {
	var first error
	expanded, _ := visitProjectReviewElementExpansion(config, func(err error, _ TemplatePublicationLocation) bool {
		first = err
		return true
	})
	return expanded, first
}

func visitProjectReviewElementExpansion(config ProjectDefinition, visit projectPublicationIssueVisitor) (ProjectDefinition, bool) {
	resources := indexBy(config.NodeResources, func(resource ProjectNodeResource) string { return resource.ID })
	elements := indexBy(config.ReviewElements, func(element ProjectReviewElementDefinition) string { return element.Key })
	var affected []TemplatePublicationLocation
	missing := make(map[TemplatePublicationLocation][]string)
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
				keys := missing[location]
				if len(keys) == 0 {
					affected = append(affected, location)
				}
				if !slices.Contains(keys, entry.ElementKey) {
					missing[location] = append(keys, entry.ElementKey)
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
		reportMissingProjectReviewElements(affected, missing, visit)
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
		plan, err := expandProjectReviewElementPlan(nil, resource.PlanDeliverables, elements)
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
			plan, err := expandProjectReviewElementPlan(node.PlanDeliverables, resources[node.ResourceID].PlanDeliverables, elements)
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

func reportMissingProjectReviewElements(affected []TemplatePublicationLocation, missing map[TemplatePublicationLocation][]string, visit projectPublicationIssueVisitor) {
	const summaryLimit = 12
	for i, location := range affected {
		keys := missing[location]
		message := "配置引用了已删除或尚未定义的评审要素：" + strings.Join(keys[:min(summaryLimit, len(keys))], "、")
		if len(keys) > summaryLimit {
			message += fmt.Sprintf("（共 %d 个要素）", len(keys))
		}
		// Publication returns the first issue. Include a short list of locations
		// there and leave the detailed per-location diagnostics to preview.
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

func expandProjectReviewElementPlan(plan, resourcePlan *ProjectPlanDeliverables, elements map[string]ProjectReviewElementDefinition) (*ProjectPlanDeliverables, error) {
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
	if len(result.FieldIDs)+len(result.Relations)+len(result.Generate) > maxPlanDeliverableSlots {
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
		entry := elements[authored.ElementKey].generation(authored.ID)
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

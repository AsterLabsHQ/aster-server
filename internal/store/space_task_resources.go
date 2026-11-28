package store

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
)

const maxSpaceTaskResources = 80
const maxExpandedTaskResourceBytes = 4 << 20

type SpaceTaskResource struct {
	ID              string                     `json:"id"`
	Key             string                     `json:"key"`
	Name            string                     `json:"name"`
	TypeID          string                     `json:"typeId"`
	WorkflowID      string                     `json:"workflowId,omitempty"`
	InputFieldIDs   []string                   `json:"inputFieldIds,omitempty"`
	Values          map[string]json.RawMessage `json:"values,omitempty"`
	EstimateMinutes *int                       `json:"estimateMinutes,omitempty"`
}

func normalizeSpaceTaskResources(resources []SpaceTaskResource) error {
	if len(resources) > maxSpaceTaskResources {
		return invalid("task_resource_limit", "最多可配置 80 个工序资源")
	}
	registry := make(map[string]bool, len(resources)*2)
	for i := range resources {
		resource := &resources[i]
		if !registerSpaceDefinition(registry, resource.ID, resource.Key, &resource.Name) ||
			!configIdentifier.MatchString(resource.TypeID) ||
			(resource.WorkflowID != "" && !configIdentifier.MatchString(resource.WorkflowID)) ||
			!validSpaceIDs(resource.InputFieldIDs, 80) || len(resource.Values) > 80 {
			return invalid("invalid_task_resource", "工序资源须有有效的名称、唯一标识和键，以及有效的工作项、流程和字段标识")
		}
		for id, raw := range resource.Values {
			if !configIdentifier.MatchString(id) || !json.Valid(raw) || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				return invalid("invalid_task_resource_values", "工序资源的预填值须使用有效字段标识和非空 JSON 值")
			}
		}
		if _, err := normalizeSchedule(&Schedule{EstimateMinutes: resource.EstimateMinutes}); err != nil {
			return err
		}
	}
	return nil
}

func visitSpaceTaskResourceIssues(config SpaceConfiguration, visit spacePublicationIssueVisitor) bool {
	if len(config.TaskResources) == 0 {
		return false
	}
	types := indexBy(config.Types, func(item SpaceType) string { return item.ID })
	fields := indexBy(config.Fields, func(item SpaceField) string { return item.ID })
	workflows := indexBy(config.Workflows, func(item SpaceWorkflow) string { return item.ID })
	for _, resource := range config.TaskResources {
		kind := types[resource.TypeID]
		location := TemplatePublicationLocation{Section: "taskResources", ID: resource.ID, Name: resource.Name}
		if !kind.IsTask {
			if visit(invalid("invalid_task_resource_type", "工序资源须选用子任务类型"), location) {
				return true
			}
			continue
		}
		if resource.WorkflowID != "" && (workflows[resource.WorkflowID].ID == "" || !slices.Contains(kind.WorkflowIDs, resource.WorkflowID)) {
			if visit(invalid("invalid_task_resource_workflow", "工序资源的流程须绑定到所选子任务类型"), location) {
				return true
			}
		}
		bound := Type{ID: kind.ID, IsTask: true}
		for _, binding := range kind.FieldBindings {
			if field, exists := fields[binding.FieldID]; exists {
				bound.Fields = append(bound.Fields, binding.asProjectField(field))
			}
		}
		if err := validateTaskTemplateValues(bound, TaskTemplateItem{Values: resource.Values, InputFieldIDs: resource.InputFieldIDs}, false); err != nil &&
			visit(err, location) {
			return true
		}
	}
	return false
}

func taskResourceIndex(definition *SpaceConfiguration) map[string]SpaceTaskResource {
	if definition == nil || len(definition.TaskResources) == 0 {
		return nil
	}
	return indexBy(definition.TaskResources, func(item SpaceTaskResource) string { return item.ID })
}

func applyTaskResource(item *TaskTemplateItem, resources map[string]SpaceTaskResource) error {
	if item.ResourceID == "" {
		return nil
	}
	resource, ok := resources[item.ResourceID]
	if !ok {
		return invalid("invalid_task_resource_reference", "子任务「"+item.Title+"」引用了当前业务定义中不存在的工序资源")
	}
	item.TypeID = resource.TypeID
	item.WorkflowID = resource.WorkflowID
	item.InputFieldIDs = slices.Clone(resource.InputFieldIDs)
	item.Values = maps.Clone(resource.Values)
	if resource.EstimateMinutes == nil {
		item.EstimateMinutes = nil
	} else {
		estimate := *resource.EstimateMinutes
		item.EstimateMinutes = &estimate
	}
	return nil
}

func materializeTaskTemplateResources(templates []TaskTemplate, definition *SpaceConfiguration, strict bool) ([]TaskTemplate, error) {
	resources := taskResourceIndex(definition)
	sizes := make(map[string]int)
	var expandedBytes int
	// Copy only packs with linked items so validation or a read projection can
	// never change a project's current revision while preparing the next one.
	var result []TaskTemplate
	for i, template := range templates {
		cloned := false
		for j, item := range template.Items {
			if item.ResourceID == "" {
				continue
			}
			if !configIdentifier.MatchString(item.ResourceID) {
				return nil, invalid("invalid_task_resource_reference", "子任务工序资源须使用当前业务定义中的有效资源标识")
			}
			if err := applyTaskResource(&item, resources); err != nil {
				if strict {
					return nil, err
				}
				continue
			}
			size, ok := sizes[item.ResourceID]
			if !ok {
				body, err := json.Marshal(resources[item.ResourceID])
				if err != nil {
					return nil, err
				}
				size = len(body)
				sizes[item.ResourceID] = size
			}
			expandedBytes += size
			if expandedBytes > maxExpandedTaskResourceBytes {
				return nil, invalid("task_resource_expansion_limit", "任务模板展开后的工序资源总量超出 4 MiB 上限")
			}
			if result == nil {
				result = slices.Clone(templates)
			}
			if !cloned {
				result[i].Items = slices.Clone(template.Items)
				cloned = true
			}
			result[i].Items[j] = item
		}
	}
	if result != nil {
		return result, nil
	}
	return templates, nil
}

// Linked fields are derived from the adopted definition. A resource revision
// does not count as a local edit to one of the task templates that uses it.
func taskTemplatesForUpgradeMerge(templates []TaskTemplate) []TaskTemplate {
	result := slices.Clone(templates)
	for i := range result {
		items := slices.Clone(result[i].Items)
		for j := range items {
			stripLinkedTaskResourceFields(&items[j])
		}
		result[i].Items = items
	}
	return result
}

func stripLinkedTaskResourceFields(item *TaskTemplateItem) {
	if item.ResourceID != "" {
		item.TypeID, item.WorkflowID = "", ""
		item.InputFieldIDs, item.Values, item.EstimateMinutes = nil, nil, nil
	}
}

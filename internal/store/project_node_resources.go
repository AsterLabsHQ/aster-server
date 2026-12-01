package store

import "slices"

type ProjectNodeResource struct {
	ID                   string   `json:"id"`
	Key                  string   `json:"key"`
	Name                 string   `json:"name"`
	Completion           string   `json:"completion"`
	RoleIDs              []string `json:"roleIds"`
	FormID               string   `json:"formId,omitempty"`
	BaseDurationWorkdays *int     `json:"baseDurationWorkdays,omitempty"`
	// Conclusion is inherited by every node that links this resource.
	Conclusion *ProjectNodeConclusion `json:"conclusion,omitempty"`
	// Generated deliverables are inherited by linked nodes at publication and runtime.
	PlanDeliverables *ProjectPlanDeliverables `json:"planDeliverables,omitempty"`
}

func normalizeProjectNodeResources(resources []ProjectNodeResource) error {
	if len(resources) > 160 {
		return invalid("project_definition_limit", "节点资源库最多配置 160 个资源")
	}
	seen := make(map[string]bool, len(resources)*2)
	for i := range resources {
		resource := &resources[i]
		resource.RoleIDs = sliceOrEmpty(resource.RoleIDs)
		if resource.Completion == "" {
			resource.Completion = "any"
		}
		if !registerProjectDefinition(seen, resource.ID, resource.Key, &resource.Name) ||
			(resource.Completion != "any" && resource.Completion != "all") ||
			!validDefinitionIDs(resource.RoleIDs, 80) ||
			(resource.FormID != "" && !configIdentifier.MatchString(resource.FormID)) {
			return invalid("invalid_project_node_resource", "节点资源的标识、键、名称、完成方式、角色或表单无效")
		}
		if !validNodeBaseDuration(resource.BaseDurationWorkdays) {
			return invalid("invalid_project_node_base_duration", "节点资源基准工期须填写 1 至 366 个工作日")
		}
		if err := normalizeProjectNodeConclusion(resource.Conclusion, resource.Completion); err != nil {
			return err
		}
		if err := normalizeProjectPlanDeliverables(&resource.PlanDeliverables); err != nil {
			return err
		}
		if resource.PlanDeliverables != nil && len(resource.PlanDeliverables.FieldIDs)+len(resource.PlanDeliverables.Relations) > 0 {
			return invalid("invalid_project_node_resource", "节点资源的交付物只支持自动生成配置")
		}
	}
	return nil
}

// Materialize the effective linked configuration in the saved definition. Each
// release pins its own node values and keeps its resource links for future edits.
func resolveProjectNodeResources(config *ProjectDefinition) {
	if len(config.NodeResources) == 0 {
		return
	}
	resources := indexBy(config.NodeResources, func(resource ProjectNodeResource) string { return resource.ID })
	for _, workflow := range config.Workflows {
		if workflow.NodeFlow == nil {
			continue
		}
		for i := range workflow.NodeFlow.Nodes {
			node := &workflow.NodeFlow.Nodes[i]
			// Preserve an explicit automatic request so draft validation can reject the resource link.
			if resource, ok := resources[node.ResourceID]; ok && node.Completion != automaticNodeCompletion {
				node.Completion = resource.Completion
				node.RoleIDs = slices.Clone(resource.RoleIDs)
				node.FormID = resource.FormID
				node.BaseDurationWorkdays = cloneNodeBaseDuration(resource.BaseDurationWorkdays)
				node.Conclusion = cloneProjectNodeConclusion(resource.Conclusion)
			}
		}
	}
}

func cloneNodeBaseDuration(days *int) *int {
	if days == nil {
		return nil
	}
	value := *days
	return &value
}

func visitProjectNodeResourceIssues(resources []ProjectNodeResource, roles map[string]ProjectRoleDefinition, forms map[string]ProjectForm, visit projectPublicationIssueVisitor) bool {
	for _, resource := range resources {
		location := TemplatePublicationLocation{Section: "nodeResources", ID: resource.ID, Name: resource.Name}
		if len(resource.RoleIDs) == 0 || slices.ContainsFunc(resource.RoleIDs, func(id string) bool { return roles[id].ID == "" }) {
			if visit(invalid("invalid_project_node_resource", "节点资源须配置至少一个已定义的负责人角色"), location) {
				return true
			}
		}
		if resource.FormID != "" && forms[resource.FormID].Context != "transition" &&
			visit(invalid("invalid_project_node_resource", "节点资源完成表单须为已定义的流转表单"), location) {
			return true
		}
	}
	return false
}

func redactProjectNodeResources(config *ProjectDefinition) {
	if len(config.NodeResources) == 0 {
		return
	}
	config.NodeResources = nil
	config.Workflows = slices.Clone(config.Workflows)
	for i := range config.Workflows {
		workflow := &config.Workflows[i]
		workflow.NodeFlow = withoutNodeResourceLinks(workflow.NodeFlow)
	}
}

func withoutNodeResourceLinks(flow *ProjectNodeFlow) *ProjectNodeFlow {
	if flow == nil || !slices.ContainsFunc(flow.Nodes, func(node ProjectWorkflowNode) bool { return node.ResourceID != "" }) {
		return flow
	}
	result := *flow
	result.Nodes = slices.Clone(flow.Nodes)
	for i := range result.Nodes {
		result.Nodes[i].ResourceID = ""
	}
	return &result
}

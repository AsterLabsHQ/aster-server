package store

import "testing"

func TestTaskTemplateOwnerNodesPublication(t *testing.T) {
	definition := SpaceConfiguration{
		Types: []SpaceType{{ID: "parent", WorkflowIDs: []string{"delivery", "status-only"}}, {ID: "task", IsTask: true}},
		Workflows: []SpaceWorkflow{
			{ID: "delivery", NodeFlow: &SpaceNodeFlow{Nodes: []SpaceWorkflowNode{{ID: "review", Completion: "any"}, {ID: "sync", Completion: automaticNodeCompletion}}}},
			{ID: "unbound", NodeFlow: &SpaceNodeFlow{Nodes: []SpaceWorkflowNode{{ID: "review", Completion: "any"}}}},
			{ID: "status-only"},
		},
	}
	types := map[string]Type{"parent": {ID: "parent", Workflow: defaultWorkflow()}, "task": {ID: "task", IsTask: true, Workflow: defaultWorkflow()}}
	for _, tc := range []struct {
		name, workflow, nodeID, code string
	}{
		{name: "ordinary task pack"},
		{name: "explicit node ownership", workflow: "delivery", nodeID: "review"},
		{name: "missing parent workflow", nodeID: "review", code: "invalid_task_template_owner_node"},
		{name: "unknown node", workflow: "delivery", nodeID: "missing", code: "invalid_task_template_owner_node"},
		{name: "automatic node", workflow: "delivery", nodeID: "sync", code: "invalid_task_template_owner_node"},
		{name: "unknown node format", workflow: "delivery", nodeID: "bad:node", code: "invalid_task_template_owner_node"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			template := TaskTemplate{ID: "pack", Name: "交付工序", ParentTypeID: "parent", ParentWorkflowID: tc.workflow,
				Items: []TaskTemplateItem{{ID: "review-item", Title: "准备评审材料", TypeID: "task", OwnerNodeID: tc.nodeID}}}
			assertTaskTemplateNodeIssue(t, validateTaskTemplateCreateForms(definition, []TaskTemplate{template}), tc.code)
			var issues []TemplatePublicationLocation
			collectTemplateTaskIssues([]TaskTemplate{template}, types, nil, &definition, false, func(err error, location TemplatePublicationLocation) {
				assertTaskTemplateNodeIssue(t, err, tc.code)
				issues = append(issues, location)
			})
			if tc.code == "" && len(issues) != 0 {
				t.Fatalf("valid node ownership got preflight issues: %+v", issues)
			}
			if tc.code != "" && (len(issues) != 1 || issues[0].ID != template.ID || issues[0].ItemID != template.Items[0].ID) {
				t.Fatalf("preflight did not locate the affected task item: %+v", issues)
			}
			if tc.nodeID != "" && tc.workflow == "" {
				assertTaskTemplateNodeIssue(t, normalizeTaskTemplates([]TaskTemplate{template}, types, nil, true), "invalid_task_template_owner_node")
			}
		})
	}
	for _, workflowID := range []string{"status-only", "unbound"} {
		template := TaskTemplate{ParentWorkflowID: workflowID, Items: []TaskTemplateItem{{ID: "item", OwnerNodeID: "review"}}}
		workflows := indexBy(definition.Workflows, func(workflow SpaceWorkflow) string { return workflow.ID })
		item, err := validateTaskTemplateOwnerNodes(template, definition.Types[0], workflows)
		assertTaskTemplateNodeIssue(t, err, "invalid_task_template_owner_node")
		if item.ID != "item" {
			t.Fatalf("invalid %q workflow lost the linked item: %+v", workflowID, item)
		}
	}
}

func TestTaskTemplateOwnerNodeSurvivesWorkflowImportRemap(t *testing.T) {
	template := TaskTemplate{ParentTypeID: "source-type", ParentWorkflowID: "source-workflow",
		Items: []TaskTemplateItem{{ID: "review-item", TypeID: "task", OwnerNodeID: "review"}, {ID: "unbound-item", TypeID: "task"}}}
	imported := rewriteImportedTemplateTasks(template, "copied", "复制的任务模板", func(kind, id string) string {
		if kind == spaceDefinitionWorkflow && id == "source-workflow" {
			return "target-workflow"
		}
		if kind == spaceDefinitionType && id == "source-type" {
			return "target-type"
		}
		return id
	})
	if imported.ParentWorkflowID != "target-workflow" || imported.ParentTypeID != "target-type" ||
		imported.Items[0].OwnerNodeID != "review" || imported.Items[1].OwnerNodeID != "" || template.ParentWorkflowID != "source-workflow" {
		t.Fatalf("import changed a workflow-local node ID or the source template: %+v, %+v", imported, template)
	}
}

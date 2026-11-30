package store_test

import (
	"ones.local/backend/internal/store"
)

func projectLocalDefinitionFixture(name string) store.ProjectDefinition {
	config := nodeFlowConfiguration()
	config.Types[0].Name = name
	config.Types[0].FieldBindings = append(config.Types[0].FieldBindings, store.ProjectFieldBinding{FieldID: "approval-note"})
	config.Types[0].RoleIDs = append(config.Types[0].RoleIDs, "release-manager")
	config.Types[0].WorkflowIDs = append(config.Types[0].WorkflowIDs, "expedited")
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "vendor", Key: "vendor", Name: "供应商"})
	config.Fields = append(config.Fields, store.ProjectField{ID: "approval-note", Key: "approval-note", Name: "本地审批意见", Kind: "text"})
	config.Roles = append(config.Roles, store.ProjectRoleDefinition{ID: "release-manager", Key: "release-manager", Name: "本地发布负责人"})
	config.Forms = append(config.Forms, store.ProjectForm{ID: "project-routing", Key: "project-routing", Name: "本地验收路径", TypeID: "delivery", Context: "transition",
		Fields: []store.ProjectFormField{{FieldID: "extended", Required: true}, {FieldID: "approval-note", Required: true}}})
	config.Workflows[0].NodeFlow.Nodes[0].FormID = "project-routing"
	config.Workflows[0].NodeFlow.Nodes[0].RoleIDs = []string{"release-manager"}
	config.Workflows = append(config.Workflows, store.ProjectWorkflow{ID: "expedited", Key: "expedited", Name: "快速交付", InitialStatusID: "queued",
		Statuses:    []store.WorkflowStatus{{ID: "queued", Name: "待确认", Category: "todo"}, {ID: "complete", Name: "已完成", Category: "done"}},
		Transitions: []store.ProjectWorkflowTransition{{From: "queued", To: "complete"}}})
	config.Relations = append(config.Relations, store.Relation{ID: "vendor-delivery", Name: "供应商", ReverseName: "交付事项", SourceTypeID: "delivery", TargetTypeID: "vendor"})
	return config
}

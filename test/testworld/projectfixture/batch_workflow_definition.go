package projectfixture

import "github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"

// BatchWorkflowMigrationDefinition configures the delivery and issue workflows used in migration scenarios.
func BatchWorkflowMigrationDefinition() configmodel.ProjectDefinition {
	return configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "delivery", Key: "delivery", Name: "交付事项", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "evidence"}},
				RoleIDs: []string{"lead", "qa"}, WorkflowIDs: []string{"delivery-flow"}, DefaultWorkflowID: "delivery-flow"},
			{ID: "issue", Key: "issue", Name: "缺陷", WorkflowIDs: []string{"issue-flow"}, DefaultWorkflowID: "issue-flow"},
		},
		Fields: []configmodel.ProjectField{{ID: "evidence", Key: "evidence", Name: "验证记录", Kind: "text"}},
		Roles: []configmodel.ProjectRoleDefinition{
			{ID: "lead", Key: "lead", Name: "负责人"},
			{ID: "qa", Key: "qa", Name: "验证人", Multiple: true},
		},
		Workflows: []configmodel.ProjectWorkflow{
			{ID: "delivery-flow", Key: "delivery-flow", Name: "交付流程", InitialStatusID: "draft", Statuses: []configmodel.WorkflowStatus{
				{ID: "draft", Name: "待开始", Category: "todo"}, {ID: "building", Name: "处理中", Category: "in_progress"},
				{ID: "released", Name: "已交付", Category: "done"},
			}, NodeFlow: &configmodel.ProjectNodeFlow{
				StartNodeID: "intake", InProgressStatusID: "building", CompletedStatusID: "released",
				Nodes: []configmodel.ProjectWorkflowNode{
					{ID: "intake", Name: "受理", Completion: "any", AssigneeMode: "role_linked", DefaultScheduleMode: "node_total", RoleIDs: []string{"lead"}},
					{ID: "review", Name: "会签", Completion: "all", AssigneeMode: "role_linked", DefaultScheduleMode: "node_total", RoleIDs: []string{"qa"}},
				},
				Edges: []configmodel.ProjectNodeEdge{{From: "intake", To: "review"}},
			}},
			{ID: "issue-flow", Key: "issue-flow", Name: "缺陷流程", InitialStatusID: "open", Statuses: []configmodel.WorkflowStatus{
				{ID: "open", Name: "待处理", Category: "todo"}, {ID: "reviewing", Name: "验证中", Category: "in_progress"},
				{ID: "closed", Name: "已关闭", Category: "done"},
			}, Transitions: []configmodel.ProjectWorkflowTransition{{From: "open", To: "reviewing"}, {From: "reviewing", To: "closed"}}},
		},
		Forms: []configmodel.ProjectForm{{ID: "evidence-form", Key: "evidence-form", Name: "验证记录表单", TypeID: "delivery",
			Context: "transition", Fields: []configmodel.ProjectFormField{{FieldID: "evidence", Required: true}}}},
	}
}

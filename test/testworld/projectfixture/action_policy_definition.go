package projectfixture

import "github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"

// ActionPolicyDefinition returns a blueprint with member- and application-sensitive actions.
func ActionPolicyDefinition() configmodel.ProjectDefinition {
	draft := NodeFlowDefinition()
	draft.Types = append(draft.Types,
		configmodel.ProjectWorkItemType{ID: "issue", Key: "issue", Name: "状态审核项", RoleIDs: []string{"lead", "developer", "qa"},
			WorkflowIDs: []string{"issue-flow"}, DefaultWorkflowID: "issue-flow", FieldBindings: []configmodel.ProjectFieldBinding{
				{FieldID: "extended"}, {FieldID: "evidence", ReadRoleIDs: []string{"qa"}, WriteRoleIDs: []string{"qa"}},
			}},
		configmodel.ProjectWorkItemType{ID: "open-entry", Key: "open-entry", Name: "沿用默认动作权限"},
		configmodel.ProjectWorkItemType{ID: "guarded-task", Key: "guarded-task", Name: "限制创建的子任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "private-entry", Key: "private-entry", Name: "仅对参与人员可见", Visibility: "participants"},
		configmodel.ProjectWorkItemType{ID: "ordinary-task", Key: "ordinary-task", Name: "普通子任务", IsTask: true},
	)
	draft.Workflows = append(draft.Workflows, configmodel.ProjectWorkflow{ID: "issue-flow", Key: "issue-flow", Name: "状态审核流", InitialStatusID: "opened",
		Statuses:    []configmodel.WorkflowStatus{{ID: "opened", Name: "待处理", Category: "todo"}, {ID: "closed", Name: "已关闭", Category: "done"}},
		Transitions: []configmodel.ProjectWorkflowTransition{{From: "opened", To: "closed", RoleIDs: []string{"qa"}, FormID: "issue-close"}},
	})
	draft.Forms = append(draft.Forms, configmodel.ProjectForm{ID: "issue-close", Key: "issue-close", Name: "提交审核证据", Context: "transition", TypeID: "issue",
		Fields: []configmodel.ProjectFormField{{FieldID: "evidence", Required: true}},
	})
	return draft
}

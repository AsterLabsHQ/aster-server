package projectfixture

import (
	"encoding/json"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
)

// RecordFlowDefinition describes role defaults and status transitions for work-item scenarios.
func RecordFlowDefinition() configmodel.ProjectDefinition {
	return configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "issue", Key: "issue", Name: "缺陷", RoleIDs: []string{"qa", "developer"}, WorkflowIDs: []string{"ordinary", "hotfix"}, DefaultWorkflowID: "ordinary",
				FieldBindings: []configmodel.ProjectFieldBinding{
					{FieldID: "severity", Required: true, DefaultValue: json.RawMessage(`"high"`)},
					{FieldID: "switch", DefaultValue: json.RawMessage("true")}, {FieldID: "effort", DefaultValue: json.RawMessage("8")},
					{FieldID: "memo", DefaultValue: json.RawMessage(`"自动备注"`)}, {FieldID: "proof"}, {FieldID: "handoff"}, {FieldID: "phase"},
				}},
			{ID: "task", Key: "task", Name: "工序任务", IsTask: true, RoleIDs: []string{"developer"}},
			{ID: "guarded-task", Key: "guarded-task", Name: "待授权任务", IsTask: true, RoleIDs: []string{"qa"}, WorkflowIDs: []string{"guarded-flow"}, DefaultWorkflowID: "guarded-flow"},
		},
		Fields: []configmodel.ProjectField{
			{ID: "severity", Key: "severity", Name: "紧急程度", Kind: "select", Options: []configmodel.Option{{ID: "high", Label: "紧急"}}},
			{ID: "switch", Key: "switch", Name: "需要回归", Kind: "boolean"}, {ID: "effort", Key: "effort", Name: "工时", Kind: "number"},
			{ID: "memo", Key: "memo", Name: "备注", Kind: "text"}, {ID: "proof", Key: "proof", Name: "验证意见", Kind: "text"},
			{ID: "handoff", Key: "handoff", Name: "交接", Kind: "text"}, {ID: "phase", Key: "phase", Name: "阶段", Kind: "text"},
			{ID: "unbound", Key: "unbound", Name: "空间独有字段", Kind: "text"},
		},
		Roles: []configmodel.ProjectRoleDefinition{{ID: "qa", Key: "qa", Name: "测试"}, {ID: "developer", Key: "developer", Name: "开发", Multiple: true}, {ID: "unbound-role", Key: "unbound-role", Name: "空间独有角色"}},
		Workflows: []configmodel.ProjectWorkflow{
			{ID: "ordinary", Key: "ordinary", Name: "常规缺陷", InitialStatusID: "open", Statuses: []configmodel.WorkflowStatus{
				{ID: "open", Name: "待处理", Category: "todo"}, {ID: "closed", Name: "已关闭", Category: "done"},
			}, Transitions: []configmodel.ProjectWorkflowTransition{{From: "open", To: "closed"}}},
			{ID: "hotfix", Key: "hotfix", Name: "紧急修复", InitialStatusID: "triage", Statuses: []configmodel.WorkflowStatus{
				{ID: "triage", Name: "待测试", Category: "todo"}, {ID: "approved", Name: "获批", Category: "done"},
			}, Transitions: []configmodel.ProjectWorkflowTransition{{From: "triage", To: "approved", RoleIDs: []string{"qa"}, FormID: "qa-form"}}},
			{ID: "unbound-flow", Key: "unbound-flow", Name: "空间独有流程", InitialStatusID: "draft", Statuses: []configmodel.WorkflowStatus{{ID: "draft", Name: "未开始", Category: "todo"}}},
			{ID: "guarded-flow", Key: "guarded-flow", Name: "任务处理", InitialStatusID: "queued", Statuses: []configmodel.WorkflowStatus{
				{ID: "queued", Name: "待处理", Category: "todo"}, {ID: "started", Name: "已开始", Category: "in_progress"}, {ID: "done", Name: "完成", Category: "done"},
			}, Transitions: []configmodel.ProjectWorkflowTransition{{From: "queued", To: "started", RoleIDs: []string{"qa"}}, {From: "started", To: "done"}}},
		},
		Forms: []configmodel.ProjectForm{
			{ID: "qa-form", Key: "qa-form", Name: "测试确认", TypeID: "issue", Context: "transition", Fields: []configmodel.ProjectFormField{{FieldID: "proof", Required: true}, {FieldID: "handoff", Required: true}}},
			{ID: "unused-form", Key: "unused-form", Name: "待启用的表单", TypeID: "issue", Context: "transition"},
		},
	}
}

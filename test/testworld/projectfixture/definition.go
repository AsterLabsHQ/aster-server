package projectfixture

import (
	"context"
	"encoding/json"
	"fmt"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
)

// CreateConfiguredProject exercises the normal template and project lifecycle.
func CreateConfiguredProject(ctx context.Context, definitions *definition.Service, actor configmodel.Actor,
	input configmodel.CreateProjectInput, config configmodel.ProjectDefinition,
) (definitionbiz.Project, error) {
	template, err := PublishTemplate(ctx, definitions, actor, input.SpaceID, config)
	if err != nil {
		return definitionbiz.Project{}, err
	}
	input.TemplateID, input.TemplateRevision = template.ID, template.Revision
	return definitions.CreateProject(ctx, actor, input)
}

// CaptureTemplate previews the project and confirms that snapshot as the same actor.
func CaptureTemplate(ctx context.Context, definitions *definition.Service, actor configmodel.Actor,
	input configmodel.CreateTemplateInput,
) (configmodel.Template, error) {
	preview, err := definitions.PreviewProjectTemplateCapture(ctx, actor, input.ProjectID)
	if err != nil {
		return configmodel.Template{}, fmt.Errorf("preview fixture template capture: %w", err)
	}
	input.CapturePreviewHash = preview.PreviewHash
	return definitions.CreateTemplate(ctx, actor, input)
}

// PublishTemplate saves a test blueprint through the ordinary template lifecycle.
func PublishTemplate(ctx context.Context, definitions *definition.Service, actor configmodel.Actor,
	spaceID string, configuration configmodel.ProjectDefinition,
) (configmodel.Template, error) {
	template, err := definitions.CreateTemplate(ctx, actor, configmodel.CreateTemplateInput{
		Name: "集成测试配置", SpaceID: spaceID, DraftOnly: true,
	})
	if err != nil {
		return configmodel.Template{}, fmt.Errorf("create fixture template: %w", err)
	}
	draft, err := definitions.TemplateDraft(ctx, actor, template.ID)
	if err != nil {
		return configmodel.Template{}, fmt.Errorf("read fixture template draft: %w", err)
	}
	saved, err := definitions.SaveTemplateDraft(ctx, actor, template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: draft.Name, Description: draft.Description, Definition: &configuration,
	})
	if err != nil {
		return configmodel.Template{}, fmt.Errorf("save fixture template draft: %w", err)
	}
	release, err := definitions.PublishTemplateDraft(ctx, actor, template.ID, configmodel.PublishProjectTemplateDraftInput{
		DraftRevision: saved.DraftRevision,
	})
	if err != nil {
		return configmodel.Template{}, fmt.Errorf("publish fixture template draft: %w", err)
	}
	return release.Template, nil
}

// SampleDefinition returns an independently editable project blueprint.
func SampleDefinition() configmodel.ProjectDefinition {
	return configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{
			{ID: "bug", Key: "bug", Name: "  缺陷  ",
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "priority", Required: true, DefaultValue: json.RawMessage(`"urgent"`)}, {FieldID: "evidence"}},
				RoleIDs:       []string{"developer", "qa"}, WorkflowIDs: []string{"regular", "hotfix"}, DefaultWorkflowID: "regular"},
			{ID: "requirement", Key: "requirement", Name: "需求",
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "priority", DefaultValue: json.RawMessage(`"normal"`)}}, RoleIDs: []string{"developer"}},
		},
		Fields: []configmodel.ProjectField{
			{ID: "priority", Key: "priority", Name: "优先级", Kind: "select", Options: []configmodel.Option{{ID: "urgent", Label: "紧急"}, {ID: "normal", Label: "普通"}}},
			{ID: "evidence", Key: "evidence", Name: "验证意见", Kind: "text"},
		},
		Roles:     []configmodel.ProjectRoleDefinition{{ID: "developer", Key: "developer", Name: "开发", Multiple: true}, {ID: "qa", Key: "qa", Name: "质量确认"}},
		Relations: []configmodel.Relation{{ID: "issue_requirement", Name: "关联需求", ReverseName: "关联缺陷", SourceTypeID: "bug", TargetTypeID: "requirement", TargetFieldID: "priority", TargetOptionID: "urgent"}},
		Workflows: []configmodel.ProjectWorkflow{
			{ID: "regular", Key: "regular", Name: "常规处理", InitialStatusID: "open", Statuses: []configmodel.WorkflowStatus{
				{ID: "open", Name: "待处理", Category: "todo"}, {ID: "closed", Name: "已关闭", Category: "done"},
			}, Transitions: []configmodel.ProjectWorkflowTransition{{From: "open", To: "closed"}}},
			{ID: "hotfix", Key: "hotfix", Name: "紧急修复", InitialStatusID: "open", Statuses: []configmodel.WorkflowStatus{
				{ID: "open", Name: "待处理", Category: "todo"}, {ID: "closed", Name: "已通过", Category: "done"},
			}, Transitions: []configmodel.ProjectWorkflowTransition{{From: "open", To: "closed", RoleIDs: []string{"qa"}, FormID: "verify"}}},
		},
		Forms: []configmodel.ProjectForm{{ID: "verify", Key: "verify", Name: "验证表单", TypeID: "bug", Context: "transition", Fields: []configmodel.ProjectFormField{{FieldID: "evidence", Required: true}}}},
	}
}

// NodeFlowDefinition returns a project blueprint with manual nodes and two branch paths.
func NodeFlowDefinition() configmodel.ProjectDefinition {
	return configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付事项",
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "extended"}, {FieldID: "evidence"}},
			RoleIDs:       []string{"lead", "developer", "qa"}, WorkflowIDs: []string{"delivery-flow"}, DefaultWorkflowID: "delivery-flow"}},
		Fields: []configmodel.ProjectField{
			{ID: "extended", Key: "extended", Name: "需要完整验证", Kind: "boolean"},
			{ID: "evidence", Key: "evidence", Name: "验证记录", Kind: "text"},
			{ID: "unbound", Key: "unbound", Name: "未绑定字段", Kind: "boolean"},
		},
		Roles: []configmodel.ProjectRoleDefinition{
			{ID: "lead", Key: "lead", Name: "负责人"}, {ID: "developer", Key: "developer", Name: "实施人"},
			{ID: "qa", Key: "qa", Name: "验证人", Multiple: true}, {ID: "unbound-role", Key: "unbound-role", Name: "外部角色"},
		},
		Workflows: []configmodel.ProjectWorkflow{{ID: "delivery-flow", Key: "delivery-flow", Name: "分支交付", InitialStatusID: "draft", Statuses: []configmodel.WorkflowStatus{
			{ID: "draft", Name: "待开始", Category: "todo"}, {ID: "building", Name: "处理中", Category: "in_progress"}, {ID: "released", Name: "已交付", Category: "done"},
		}, NodeFlow: &configmodel.ProjectNodeFlow{
			StartNodeID: "intake", InProgressStatusID: "building", CompletedStatusID: "released",
			Nodes: []configmodel.ProjectWorkflowNode{
				{ID: "intake", Name: "受理", Completion: "any", AssigneeMode: "role_linked", DefaultScheduleMode: "node_total", RoleIDs: []string{"lead"}, FormID: "routing-form"},
				{ID: "build", Name: "实施", Completion: "any", AssigneeMode: "role_linked", DefaultScheduleMode: "node_total", RoleIDs: []string{"developer"}},
				{ID: "verify", Name: "完整验证", Completion: "all", AssigneeMode: "role_linked", DefaultScheduleMode: "node_total", RoleIDs: []string{"qa"}, FormID: "verification-form"},
				{ID: "quick", Name: "快速检查", Completion: "any", AssigneeMode: "role_linked", DefaultScheduleMode: "node_total", RoleIDs: []string{"qa"}},
				{ID: "ship", Name: "交付", Completion: "any", AssigneeMode: "role_linked", DefaultScheduleMode: "node_total", RoleIDs: []string{"lead"}, ReturnToNodeIDs: []string{"intake", "quick"}},
			},
			Edges: []configmodel.ProjectNodeEdge{
				{From: "intake", To: "build"},
				{From: "intake", To: "verify", Condition: &configmodel.ProjectNodeCondition{FieldID: "extended", Equals: json.RawMessage("true")}},
				{From: "intake", To: "quick", Otherwise: true},
				{From: "build", To: "ship"}, {From: "verify", To: "ship"}, {From: "quick", To: "ship"},
			},
		}}},
		Forms: []configmodel.ProjectForm{
			{ID: "routing-form", Key: "routing-form", Name: "选择验证路径", TypeID: "delivery", Context: "transition", Fields: []configmodel.ProjectFormField{{FieldID: "extended", Required: true}}},
			{ID: "verification-form", Key: "verification-form", Name: "提交验证记录", TypeID: "delivery", Context: "transition", Fields: []configmodel.ProjectFormField{{FieldID: "evidence", Required: true}}},
		},
	}
}

// TaskTemplateRoleWorkflowDefinition returns the role and workflow blueprint for task template scenarios.
func TaskTemplateRoleWorkflowDefinition() configmodel.ProjectDefinition {
	workflow := func(id, name, initial, category, final string) configmodel.ProjectWorkflow {
		return configmodel.ProjectWorkflow{ID: id, Key: id, Name: name, InitialStatusID: initial,
			Statuses:    []configmodel.WorkflowStatus{{ID: initial, Name: "初始", Category: category}, {ID: final, Name: "完成", Category: "done"}},
			Transitions: []configmodel.ProjectWorkflowTransition{{From: initial, To: final}},
		}
	}
	return configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "deliverable", Key: "deliverable", Name: "交付项", RoleIDs: []string{"builders", "reviewer", "coordinator"}},
			{ID: "task", Key: "task", Name: "通用交付任务", IsTask: true, WorkflowIDs: []string{"standard", "verification", "already-started"}, DefaultWorkflowID: "standard"},
			{ID: "unrelated", Key: "unrelated", Name: "不适用角色及流程的工作项", RoleIDs: []string{"other-role"}, WorkflowIDs: []string{"foreign-workflow"}, DefaultWorkflowID: "foreign-workflow"},
		},
		Roles: []configmodel.ProjectRoleDefinition{
			{ID: "builders", Key: "builders", Name: "多人实施", Multiple: true},
			{ID: "reviewer", Key: "reviewer", Name: "验收"},
			{ID: "coordinator", Key: "coordinator", Name: "协调"},
			{ID: "other-role", Key: "other-role", Name: "其他类型才配置的角色"},
		},
		Workflows: []configmodel.ProjectWorkflow{
			workflow("standard", "常规流程", "ready", "todo", "completed"),
			workflow("verification", "验收流程", "review-ready", "todo", "verified"),
			workflow("already-started", "已开始流程", "started", "in_progress", "resolved"),
			workflow("foreign-workflow", "其他类型的流程", "other-ready", "todo", "other-done"),
		},
	}
}

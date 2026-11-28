package store

import (
	"encoding/json"
	"slices"
)

type builtinProjectTemplate struct {
	id, name, description string
	configuration         func() ProjectConfig
}

var builtinProjectTemplates = []builtinProjectTemplate{
	{id: "blank", name: "空白项目", description: "从空白开始，定义自己的类型、字段、关系和流程", configuration: func() ProjectConfig { return ProjectConfig{} }},
	{id: "software", name: "软件研发", description: "迭代、需求、缺陷及研发任务，包含评审、验证和重开路径", configuration: softwareConfig},
	{id: "content", name: "内容制作", description: "镜头、资产和制作任务，包含角色与道具关联", configuration: contentConfig},
}

func builtinTemplates() []Template {
	templates := make([]Template, len(builtinProjectTemplates))
	for i, definition := range builtinProjectTemplates {
		templates[i] = definition.metadata()
	}
	return templates
}

func findBuiltinProjectTemplate(id string) (builtinProjectTemplate, bool) {
	index := slices.IndexFunc(builtinProjectTemplates, func(template builtinProjectTemplate) bool { return template.id == id })
	if index < 0 {
		return builtinProjectTemplate{}, false
	}
	return builtinProjectTemplates[index], true
}

func (template builtinProjectTemplate) metadata() Template {
	return Template{ID: template.id, Name: template.name, Description: template.description, Revision: 1,
		SampleDataAvailable: projectTemplateOffersSamples(template.id)}
}

func (template builtinProjectTemplate) projectConfig() ProjectConfig {
	config := template.configuration()
	if config.Modules == nil {
		config.Modules = defaultModulesForTypes(config.Types)
	}
	return config
}

func softwareConfig() ProjectConfig {
	return ProjectConfig{
		Types: []Type{
			{ID: "iteration", Key: "iteration", Name: "迭代",
				Fields: []Field{{ID: "iteration_goal", Key: "goal", Name: "迭代目标", Kind: "text"}}},
			{ID: "requirement", Key: "requirement", Name: "需求",
				Fields: []Field{
					{ID: "requirement_acceptance", Key: "acceptance", Name: "验收标准", Kind: "text"},
					{ID: "requirement_priority", Key: "priority", Name: "优先级", Kind: "select", Options: priorityOptions()},
				},
				Workflow: &Workflow{
					InitialStatusID: "backlog",
					Statuses: []WorkflowStatus{
						{ID: "backlog", Name: "待规划", Category: "todo"},
						{ID: "review", Name: "需求评审", Category: "in_progress"},
						{ID: "development", Name: "开发中", Category: "in_progress"},
						{ID: "released", Name: "已上线", Category: "done"},
					},
					Transitions: []WorkflowTransition{
						{"backlog", "review"}, {"review", "backlog"}, {"review", "development"},
						{"development", "review"}, {"development", "released"},
					},
				}},
			{ID: "bug", Key: "bug", Name: "缺陷",
				Fields: []Field{
					{ID: "bug_steps", Key: "steps", Name: "复现步骤", Kind: "text"},
					{ID: "bug_severity", Key: "severity", Name: "严重程度", Kind: "select",
						Options: []Option{{"blocking", "阻断"}, {"major", "严重"}, {"minor", "一般"}}},
				},
				Workflow: &Workflow{
					InitialStatusID: "reported",
					Statuses: []WorkflowStatus{
						{ID: "reported", Name: "待确认", Category: "todo"},
						{ID: "fixing", Name: "修复中", Category: "in_progress"},
						{ID: "verification", Name: "待验证", Category: "in_progress"},
						{ID: "closed", Name: "已关闭", Category: "done"},
					},
					Transitions: []WorkflowTransition{
						{"reported", "fixing"}, {"fixing", "verification"}, {"verification", "fixing"},
						{"verification", "closed"}, {"closed", "reported"},
					},
				}},
			{ID: "task", Key: "task", Name: "研发任务", IsTask: true,
				Fields: []Field{{ID: "task_estimate", Key: "estimate", Name: "预估工时", Kind: "number"}}},
		},
		Relations: []Relation{
			{ID: "iteration_requirement", Name: "迭代需求", ReverseName: "所属迭代",
				SourceTypeID: "iteration", TargetTypeID: "requirement", TargetMax: one()},
			{ID: "requirement_bug", Name: "关联缺陷", ReverseName: "相关需求",
				SourceTypeID: "requirement", TargetTypeID: "bug"},
		},
		TaskTemplates: []TaskTemplate{{
			ID: "requirement_delivery", Name: "需求交付", ParentTypeID: "requirement",
			Items: []TaskTemplateItem{
				{ID: "develop", Title: "开发实现", TypeID: "task"},
				{ID: "verify", Title: "测试验收", TypeID: "task", DependsOn: []string{"develop"}},
			},
		}},
	}
}

func contentConfig() ProjectConfig {
	return ProjectConfig{
		Types: []Type{
			{ID: "shot", Key: "shot", Name: "镜头", Fields: []Field{
				{ID: "shot_code", Key: "code", Name: "镜头编号", Kind: "text"},
				{ID: "shot_frames", Key: "frames", Name: "帧数", Kind: "number"},
			}},
			{ID: "asset", Key: "asset", Name: "资产", Fields: []Field{
				{ID: "asset_class", Key: "category", Name: "资产类别", Kind: "select", Required: true,
					Options: []Option{{"character", "角色"}, {"prop", "道具"}, {"environment", "场景"}}},
			}},
			{ID: "task", Key: "task", Name: "制作任务", IsTask: true, Fields: []Field{
				{ID: "task_step", Key: "step", Name: "工序", Kind: "select",
					Options: []Option{{"modeling", "建模"}, {"rigging", "绑定"}, {"animation", "动画"}, {"compositing", "合成"}}},
			}},
		},
		Relations: []Relation{
			{ID: "cast", Name: "出场角色", ReverseName: "出现镜头", SourceTypeID: "shot",
				TargetTypeID: "asset", TargetFieldID: "asset_class", TargetOptionID: "character"},
			{ID: "props", Name: "使用道具", ReverseName: "使用镜头", SourceTypeID: "shot",
				TargetTypeID: "asset", TargetFieldID: "asset_class", TargetOptionID: "prop"},
		},
		TaskTemplates: []TaskTemplate{{
			ID: "shot_production", Name: "镜头制作", ParentTypeID: "shot",
			Items: []TaskTemplateItem{
				{ID: "animate", Title: "镜头动画", TypeID: "task",
					Values: map[string]json.RawMessage{"task_step": json.RawMessage(`"animation"`)}},
				{ID: "composite", Title: "镜头合成", TypeID: "task", DependsOn: []string{"animate"},
					Values: map[string]json.RawMessage{"task_step": json.RawMessage(`"compositing"`)}},
			},
		}},
	}
}

func priorityOptions() []Option {
	return []Option{{"high", "高"}, {"normal", "普通"}, {"low", "低"}}
}

func one() *int {
	value := 1
	return &value
}

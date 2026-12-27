package projectfixture

import (
	"encoding/json"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
)

// ReviewElementDefinition configures a requirement review and its generated review elements.
func ReviewElementDefinition() configmodel.ProjectDefinition {
	statuses := []configmodel.WorkflowStatus{{ID: "draft", Name: "待开始", Category: "todo"},
		{ID: "active", Name: "评审中", Category: "in_progress"}, {ID: "done", Name: "已完成", Category: "done"}}
	elementConclusion := &configmodel.ProjectNodeConclusion{Options: []configmodel.ProjectNodeConclusionOption{
		{ID: "go", Name: "Go", Outcome: configengine.NodeConclusionPassed},
		{ID: "risk", Name: "Go with risk", Outcome: configengine.NodeConclusionPassed},
		{ID: "nogo", Name: "Not go", Outcome: configengine.NodeConclusionFailed},
	}}
	return configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "requirement", Key: "requirement", Name: "需求", RoleIDs: []string{"pm"},
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "highload"}},
				WorkflowIDs:   []string{"requirement-review"}, DefaultWorkflowID: "requirement-review"},
			{ID: "element", Key: "element", Name: "评审要素", RoleIDs: []string{"owner"},
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "checklist"}},
				WorkflowIDs:   []string{"element-flow"}, DefaultWorkflowID: "element-flow"},
		},
		Fields: []configmodel.ProjectField{
			{ID: "highload", Key: "highload", Name: "高并发场景", Kind: "boolean"},
			{ID: "checklist", Key: "checklist", Name: "评审清单", Kind: "text"},
		},
		Roles: []configmodel.ProjectRoleDefinition{{ID: "pm", Key: "pm", Name: "产品经理"}, {ID: "owner", Key: "owner", Name: "要素负责人"}},
		Workflows: []configmodel.ProjectWorkflow{
			{ID: "requirement-review", Key: "requirement-review", Name: "需求评审", InitialStatusID: "draft", Statuses: statuses,
				NodeFlow: &configmodel.ProjectNodeFlow{StartNodeID: "review", InProgressStatusID: "active", CompletedStatusID: "done",
					Nodes: []configmodel.ProjectWorkflowNode{{ID: "review", Name: "评审会", Completion: "any", AssigneeMode: "role_linked", DefaultScheduleMode: "node_total", RoleIDs: []string{"pm"},
						PlanDeliverables: &configmodel.ProjectPlanDeliverables{Generate: []configmodel.ProjectPlanDeliverableGeneration{
							{ID: "api", TargetTypeID: "element", WorkflowID: "element-flow", ConclusionNodeID: "decide", Title: "接口设计", RequireCompletion: true,
								Values: map[string]json.RawMessage{"checklist": json.RawMessage(`"契约、错误码、兼容性"`)}},
							{ID: "perf", TargetTypeID: "element", Title: "容量评估", RequireCompletion: true,
								Conditions: []configmodel.ProjectNodeCondition{{FieldID: "highload", Equals: json.RawMessage("true")}}},
							{ID: "ux", TargetTypeID: "element", Title: "交互走查"},
						}}}}}},
			{ID: "element-flow", Key: "element-flow", Name: "要素结论", InitialStatusID: "draft", Statuses: statuses,
				NodeFlow: &configmodel.ProjectNodeFlow{StartNodeID: "decide", InProgressStatusID: "active", CompletedStatusID: "done",
					Nodes: []configmodel.ProjectWorkflowNode{{ID: "decide", Name: "部门结论", Completion: "any", AssigneeMode: "role_linked", DefaultScheduleMode: "node_total", RoleIDs: []string{"owner"},
						Conclusion: elementConclusion}}}},
		},
	}
}

// ReviewConclusionDefinition configures a three-person review with an aggregate decision.
func ReviewConclusionDefinition() configmodel.ProjectDefinition {
	configuration := NodeFlowDefinition()
	flow := configuration.Workflows[0].NodeFlow
	percent := 50
	conclusion := &configmodel.ProjectNodeConclusion{
		Options: []configmodel.ProjectNodeConclusionOption{
			{ID: "go", Name: "Go", Outcome: configmodel.NodeConclusionPassed},
			{ID: "risk", Name: "Go with risk", Outcome: configmodel.NodeConclusionPassed},
			{ID: "nogo", Name: "Not go", Outcome: configmodel.NodeConclusionFailed},
		},
		Comment: configengine.NodeConclusionCommentOptional,
		Overall: configengine.NodeConclusionOverallRule,
		Rules: []configmodel.ProjectNodeConclusionRule{{OptionID: "nogo", WhenOptionIDs: []string{"nogo"},
			Comparison: configengine.NodeConclusionMoreThan, Percent: &percent}},
		FallbackOptionID: "go",
		RequirePass:      true,
	}
	// The countersigned verification node becomes a three-person review.
	flow.Nodes[2].Conclusion = conclusion
	return configuration
}

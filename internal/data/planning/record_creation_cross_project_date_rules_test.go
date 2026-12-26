package planning_test

import (
	"encoding/json"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPresetSelectsDateRuleProjectsOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	author, actor := definitionActorForTest(admin), workItemActor(admin)
	space, err := world.Definition.CreateSpace(ctx, author, "工作项预设与排期")
	must(t, err)
	def := projectfixture.NodeFlowDefinition()
	def.Types = append(def.Types, configmodel.ProjectWorkItemType{ID: "source-task", Key: "source-task", Name: "前置任务", IsTask: true})
	workflow := def.Workflows[0].ID
	def.Workflows[0].NodeFlow.CrossProjectDateRulePresets = []configmodel.ProjectCrossProjectDateRulePreset{{
		ID: "arrival", PeerKey: "upstream", NodeID: "intake", Direction: "peer_to_local", SourceDate: "finish", TargetDate: "start",
	}}
	def.Workflows = append(def.Workflows, configmodel.ProjectWorkflow{
		ID: "local", Key: "local", Name: "独立交付", InitialStatusID: "open",
		Statuses: []configmodel.WorkflowStatus{{ID: "open", Name: "待处理", Category: "todo"}},
	})
	def.Types[0].WorkflowIDs = append(def.Types[0].WorkflowIDs, "local")
	def.Types[0].DefaultWorkflowID = "local"
	def.Types[0].WorkflowSelectionRules = []configmodel.WorkflowSelectionRule{{
		ID: "delivery-check", WorkflowID: workflow,
		Conditions: []configmodel.ProjectFormCondition{{FieldID: "extended", Equals: json.RawMessage("true")}},
	}}
	release := publishPlanTemplate(t, world, admin, space.ID, def)
	project := configmodel.CreateProjectInput{Name: "上游", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision}
	upstream, err := world.Definition.CreateProject(ctx, author, project)
	must(t, err)
	source, err := world.WorkItems.CreateWorkItem(ctx, actor, upstream.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "source-task", Title: "排期来源", Schedule: &workitemmodel.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-07"},
	}, "")
	must(t, err)
	project.Name = "下游"
	target, err := world.Definition.CreateProject(ctx, author, project)
	must(t, err)
	_, err = world.Planning.ReplaceProjectCrossProjectDateRuleBindings(ctx, planningActor(admin), target.ID, planningmodel.ReplaceProjectCrossProjectDateRuleBindingsInput{
		Bindings: []planningmodel.ProjectCrossProjectDateRuleBinding{{
			WorkflowID: workflow, Key: "upstream", CrossProjectPlanEndpoint: planningmodel.CrossProjectPlanEndpoint{
				ProjectID: upstream.ID, RootRecordID: source.ID, ActivityID: "record:" + source.ID,
			},
		}},
	})
	must(t, err)
	preset, err := world.WorkItems.CreateRecordPreset(ctx, actor, target.ID, workitemmodel.CreateRecordPresetInput{
		Name: "交接", Title: "下游交付", TypeID: "delivery", Values: map[string]json.RawMessage{"extended": json.RawMessage("true")},
	})
	must(t, err)
	input := workitemmodel.CreateWorkItemInput{TypeID: "delivery", PresetID: preset.ID}
	item, err := world.WorkItems.CreateWorkItem(ctx, actor, target.ID, input, "planned")
	must(t, err)
	rules, err := world.Planning.ListCrossProjectPlanDateRules(ctx, planningActor(admin), target.ID, item.ID, planningmodel.CrossProjectPlanDateRuleQuery{})
	must(t, err)
	if item.WorkflowID != workflow || len(rules.Items) != 1 {
		t.Fatalf("preset workflow = %s, rules = %+v", item.WorkflowID, rules.Items)
	}
	input.Values = map[string]json.RawMessage{"extended": json.RawMessage("false")}
	local, err := world.WorkItems.CreateWorkItem(ctx, actor, target.ID, input, "local")
	must(t, err)
	if local.WorkflowID != "local" {
		t.Fatalf("explicit override selected %s", local.WorkflowID)
	}
}

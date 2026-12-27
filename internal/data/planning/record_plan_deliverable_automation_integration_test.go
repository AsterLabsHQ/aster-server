package planning_test

import (
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestAutomationGeneratedPlanDeliverableAuthorizationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "自动化生成交付物")
	must(t, err)
	configuration := projectfixture.NodeFlowDefinition()
	configuration.Types = append(configuration.Types,
		configmodel.ProjectWorkItemType{ID: "trigger", Key: "trigger", Name: "触发项"},
		configmodel.ProjectWorkItemType{ID: "artifact", Key: "artifact", Name: "受限交付件",
			ActionPolicy: &configmodel.WorkItemActionPolicy{Create: &configmodel.WorkItemActionRule{}}},
	)
	configuration.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables = &configmodel.ProjectPlanDeliverables{
		Generate: []configmodel.ProjectPlanDeliverableGeneration{{ID: "packet", TargetTypeID: "artifact", Title: "自动化交付物"}},
	}
	release := publishPlanTemplate(t, repo, admin, space.ID, configuration)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "自动化交付物权限", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	installation := installLinkTestApplication(t, repo, admin, project, "交付物自动化", "editor",
		[]string{"events:read", "work_items:read", "work_items:write"})
	const ruleID = "generate-deliverable"
	_, err = repo.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, automationmodel.AutomationRuleInput{
		Name: "创建受限交付件的母项", InstallationID: installation.Installation.ID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "trigger"},
		Actions: []automationmodel.AutomationAction{{Kind: "create_record", TypeID: "delivery", Title: "自动化母项"}},
	})
	must(t, err)
	source, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "trigger", Title: "开始自动化"}, "")
	must(t, err)
	history, err := repo.WorkItems.RecordHistory(ctx, workItemActor(admin), project.ID, source.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(history.Items) != 1 || history.Items[0].Type != "work_item.created" {
		t.Fatalf("unexpected trigger work item history: %+v", history)
	}
	assertNoOutput := func() {
		t.Helper()
		var workItems, bindings int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM records WHERE (tenant_id,project_id)=($1,$2)),
			(SELECT count(*) FROM record_plan_generated_deliverables WHERE (tenant_id,project_id)=($1,$2))`,
			admin.TenantID, project.ID).Scan(&workItems, &bindings))
		if workItems != 1 || bindings != 0 {
			t.Fatalf("authorization failure left work items=%d, bindings=%d", workItems, bindings)
		}
	}
	const denied = "record_action_forbidden"
	preview, err := repo.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, ruleID, automationmodel.AutomationPreviewInput{EventID: history.Items[0].ID})
	must(t, err)
	if preview.Status != "failed" || preview.ReasonCode != denied {
		t.Fatalf("dry run failed to check the generated type's permission: %+v", preview)
	}
	assertNoOutput()
	drainAutomation(t, ctx, repo)
	runs, err := repo.Automation.ListAutomationRuns(ctx, automationActor(admin), project.ID, ruleID, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 1 || runs.Items[0].Status != "failed" || runs.Items[0].ReasonCode != denied || runs.Items[0].ResultRecordID != "" {
		t.Fatalf("automation run disagreed with the dry run: %+v", runs)
	}
	assertNoOutput()
}

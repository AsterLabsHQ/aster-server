package store_test

import (
	"testing"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/store"
)

func TestAutomationGeneratedPlanDeliverableAuthorizationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.NewTestAutomationStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "自动化生成交付物")
	must(t, err)
	configuration := nodeFlowConfiguration()
	configuration.Types = append(configuration.Types,
		store.ProjectWorkItemType{ID: "trigger", Key: "trigger", Name: "触发项"},
		store.ProjectWorkItemType{ID: "artifact", Key: "artifact", Name: "受限交付件",
			ActionPolicy: &store.WorkItemActionPolicy{Create: &store.WorkItemActionRule{}}},
	)
	configuration.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables = &store.ProjectPlanDeliverables{
		Generate: []store.ProjectPlanDeliverableGeneration{{ID: "packet", TargetTypeID: "artifact", Title: "自动化交付物"}},
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, configuration)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "自动化交付物权限", SpaceID: space.ID}, release.Revision)
	must(t, err)
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	installation := installLinkTestApplication(t, repo, admin, project, "交付物自动化", "editor",
		[]string{store.ApplicationScopeEventsRead, store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite})
	const ruleID = "generate-deliverable"
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, store.AutomationRuleInput{
		Name: "创建受限交付件的母项", InstallationID: installation.Installation.ID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: "work_item.created", TypeID: "trigger"},
		Action:  store.AutomationAction{Kind: "create_record", TypeID: "delivery", Title: "自动化母项"},
	})
	must(t, err)
	source, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "trigger", Title: "开始自动化"}, "")
	must(t, err)
	history, err := readWorkItemRecordHistory(repo, ctx, admin, project.ID, source.ID, store.RecordPageQuery{})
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
	preview, err := store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.AutomationPreviewInput{EventID: history.Items[0].ID})
	must(t, err)
	if preview.Status != "failed" || preview.ReasonCode != denied {
		t.Fatalf("dry run failed to check the generated type's permission: %+v", preview)
	}
	assertNoOutput()
	drainAutomation(t, ctx, repo)
	runs, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 1 || runs.Items[0].Status != "failed" || runs.Items[0].ReasonCode != denied || runs.Items[0].ResultRecordID != "" {
		t.Fatalf("automation run disagreed with the dry run: %+v", runs)
	}
	assertNoOutput()
}

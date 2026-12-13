package server_test

import (
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordWorkflowVersionOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, actor), "流程版本")
	must(t, err)
	release := publishAPITestTemplate(t, world, actor, space.ID, projectfixture.SampleDefinition())
	project, err := createAPITestProjectFromTemplate(t, ctx, world, actor, configmodel.CreateProjectInput{Name: "流程版本", SpaceID: space.ID}, release)
	must(t, err)

	create := func(kind, workflow, title string) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, WorkflowID: workflow}, "")
		must(t, err)
		return item
	}
	assertDetail := func(id string, want bool) workitemmodel.Record {
		t.Helper()
		item, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, actor), project.ID, id)
		must(t, err)
		if item.HasNewWorkflowVersion != want {
			t.Fatalf("work item %s hasNewWorkflowVersion = %t, want %t", id, item.HasNewWorkflowVersion, want)
		}
		return item
	}
	assertFilter := func(want bool, ids ...string) {
		t.Helper()
		page, err := world.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, workitemquery.RecordQueryInput{HasNewWorkflowVersion: &want})
		must(t, err)
		if len(page.Items) != len(ids) {
			t.Fatalf("workflow version filter %t returned %d items, want %d", want, len(page.Items), len(ids))
		}
		wanted := make(map[string]bool, len(ids))
		for _, id := range ids {
			wanted[id] = true
		}
		for _, row := range page.Items {
			if !wanted[row.ID] || row.HasNewWorkflowVersion == nil || *row.HasNewWorkflowVersion != want {
				t.Fatalf("unexpected work item in workflow version filter %t: %+v", want, row)
			}
			delete(wanted, row.ID)
		}
	}
	regular := create("bug", "regular", "常规")
	hotfix := create("bug", "hotfix", "紧急")
	fallback := create("requirement", "", "需求")
	assertDetail(regular.ID, false)
	assertFilter(false, regular.ID, hotfix.ID, fallback.ID)

	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, actor), project.ID)
	must(t, err)
	_, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, actor), project.ID, configmodel.ProjectContentInput{Revision: config.Revision,
		Modules: []configmodel.Module{{ID: "bugs", Name: "缺陷", TypeID: "bug"}}})
	must(t, err)
	newerRegular := create("bug", "regular", "模块更新之后的常规工作项")
	assertDetail(regular.ID, false)
	assertFilter(true)
	assertFilter(false, regular.ID, newerRegular.ID, hotfix.ID, fallback.ID)

	_, err = editAPITestProjectDefinition(t, world, actor, project.ID, func(definition *configmodel.ProjectDefinition) {
		definition.Workflows[1].Statuses[1].Name = "紧急修复完成"
	})
	must(t, err)
	after := assertDetail(hotfix.ID, true)
	if after.Workflow.Statuses[1].Name != hotfix.Workflow.Statuses[1].Name {
		t.Fatal("publishing a new definition changed the work item's pinned workflow")
	}
	assertDetail(regular.ID, false)
	newHotfix := create("bug", "hotfix", "使用新流程的紧急修复")
	assertDetail(newHotfix.ID, false)
	assertFilter(true, hotfix.ID)
	assertFilter(false, regular.ID, newerRegular.ID, fallback.ID, newHotfix.ID)

	_, err = editAPITestProjectDefinition(t, world, actor, project.ID, func(definition *configmodel.ProjectDefinition) {
		definition.Types[0].WorkflowIDs = []string{"regular"}
		definition.Workflows = definition.Workflows[:1]
	})
	must(t, err)
	assertDetail(newHotfix.ID, true)
	assertFilter(true, hotfix.ID, newHotfix.ID)
}

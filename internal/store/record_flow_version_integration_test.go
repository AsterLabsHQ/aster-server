package store_test

import (
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordWorkflowVersionOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	actor := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(actor), "流程版本")
	must(t, err)
	release := publishDefinitionFixture(t, repo, actor, space.ID, sampleProjectDefinition())
	project, err := createProjectFromDefinition(ctx, repo, actor, store.CreateProjectInput{Name: "流程版本", SpaceID: space.ID}, release.Revision)
	must(t, err)

	create := func(kind, workflow, title string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{TypeID: kind, Title: title, WorkflowID: workflow}, "")
		must(t, err)
		return item
	}
	assertDetail := func(id string, want bool) store.Record {
		t.Helper()
		item, err := readWorkItemRecord(repo, ctx, actor, project.ID, id)
		must(t, err)
		if item.HasNewWorkflowVersion != want {
			t.Fatalf("work item %s hasNewWorkflowVersion = %t, want %t", id, item.HasNewWorkflowVersion, want)
		}
		return item
	}
	assertFilter := func(want bool, ids ...string) {
		t.Helper()
		page, err := queryRecords(repo, ctx, actor, project.ID, store.RecordQueryInput{HasNewWorkflowVersion: &want})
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

	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(actor), project.ID)
	must(t, err)
	_, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(actor), project.ID, store.ProjectContentInput{Revision: config.Revision,
		Modules: []store.Module{{ID: "bugs", Name: "缺陷", TypeID: "bug"}}})
	must(t, err)
	newerRegular := create("bug", "regular", "模块更新之后的常规工作项")
	assertDetail(regular.ID, false)
	assertFilter(true)
	assertFilter(false, regular.ID, newerRegular.ID, hotfix.ID, fallback.ID)

	_, err = editProjectDefinition(ctx, repo, actor, project.ID, func(definition *store.ProjectDefinition) {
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

	_, err = editProjectDefinition(ctx, repo, actor, project.ID, func(definition *store.ProjectDefinition) {
		definition.Types[0].WorkflowIDs = []string{"regular"}
		definition.Workflows = definition.Workflows[:1]
	})
	must(t, err)
	assertDetail(newHotfix.ID, true)
	assertFilter(true, hotfix.ID, newHotfix.ID)
}

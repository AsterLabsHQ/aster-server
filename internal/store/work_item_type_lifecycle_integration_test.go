package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func TestWorkItemTypeLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.NewTestAutomationStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "配置类型生命周期")
	must(t, err)
	initialDraft := sampleProjectDefinition()
	initialDraft.Revision = 1
	initial := publishDefinitionFixture(t, repo, admin, space.ID, initialDraft)
	createProject := func(name string) store.Project {
		t.Helper()
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
			Name: name, SpaceID: space.ID}, initial.Revision)
		must(t, err)
		return project
	}
	project, sibling := createProject("控制采用范围"), createProject("固定旧版本")
	scopes := []string{store.ApplicationScopeEventsRead, openplatformfixture.ApplicationScopeEventsManage, store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	install := installLinkTestApplication(t, repo, admin, project, "生命周期联动", "editor", scopes)
	app := issueEventTestPrincipal(t, repo, install, nil)
	subscription, err := openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(app), openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: install.Installation.ID, ProjectID: project.ID,
		EventTypes: []string{"project.config_published"},
	})
	must(t, err)

	bugInput := store.CreateRecordInput{TypeID: "bug", Title: "停用前创建的缺陷"}
	bug, err := createRecordForTest(repo, ctx, admin, project.ID, bugInput, "historical-bug")
	must(t, err)
	createRequirement := func(title string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: "requirement", Title: title, Values: map[string]json.RawMessage{"priority": json.RawMessage(`"urgent"`)},
		}, "")
		must(t, err)
		return record
	}
	anchor := createRequirement("用于保留历史关联的需求")
	link, err := workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(admin), project.ID, store.CreateLinkInput{
		RelationID: "issue_requirement", SourceID: bug.ID, TargetID: anchor.ID,
	})
	must(t, err)
	const ruleID = "lifecycle-create"
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, store.AutomationRuleInput{
		Name: "按需求生成缺陷", InstallationID: install.Installation.ID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: "work_item.created", TypeID: "requirement"},
		Action:  store.AutomationAction{Kind: "create_record", TypeID: "bug", Title: "自动创建的缺陷"},
	})
	must(t, err)

	publish := func(disabled bool) definitionVersion {
		t.Helper()
		draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
		must(t, err)
		for i := range draft.Types {
			if draft.Types[i].ID == "bug" {
				draft.Types[i].Disabled = disabled
			}
		}
		return publishDefinitionFixture(t, repo, admin, space.ID, draft)
	}
	checkSchema := func(disabled bool, revision int64) {
		t.Helper()
		schema, err := readWorkItemProjectRecordSchema(repo, ctx, app, project.ID)
		must(t, err)
		kind := schemaTestType(t, schema, "bug")
		if schema.ConfigRevision != revision || kind.Disabled != disabled || len(kind.Workflows) != 2 || len(schema.Relations) != 1 {
			t.Fatalf("unexpected app schema and revision: %+v", schema)
		}
	}
	adopt := func(release definitionVersion, revision int64) store.ProjectConfig {
		t.Helper()
		preview, err := previewDefinitionFixturePublication(ctx, repo, admin, project.ID, release.Revision)
		must(t, err)
		if preview.ProjectRevision != revision || len(preview.Issues) != 0 || len(preview.RemovedTypeIDs) != 0 ||
			!slices.Equal(preview.UpdatedTypeIDs, []string{"bug"}) {
			t.Fatalf("availability should appear as an update: %+v", preview)
		}
		if release.Configuration.Types[0].Disabled && !slices.Equal(preview.DisabledTypeIDs, []string{"bug"}) ||
			!release.Configuration.Types[0].Disabled && !slices.Equal(preview.ReenabledTypeIDs, []string{"bug"}) {
			t.Fatalf("adoption did not explain the direction of the change: %+v", preview)
		}
		config, err := publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, revision, release.Revision)
		must(t, err)
		return config
	}

	disabled := publish(true)
	checkSchema(false, 1)
	before, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(app), subscription.ID, openplatformfixture.EventFeedQuery{})
	must(t, err)
	if len(before.Items) != 0 {
		t.Fatalf("publishing a fixture changed a project's active definition: %+v", before)
	}
	config := adopt(disabled, 1)
	checkSchema(true, config.Revision)
	after, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(app), subscription.ID, openplatformfixture.EventFeedQuery{Cursor: before.NextCursor})
	must(t, err)
	if !slices.ContainsFunc(after.Items, func(event eventkit.SubscriptionEvent) bool {
		return event.Type == "project.config_published" && event.Resource.Revision == config.Revision
	}) {
		t.Fatalf("application subscription did not receive the configuration revision: %+v", after)
	}
	for _, actor := range []store.Principal{admin, app} {
		_, err := readWorkItemCreateRecordForm(repo, ctx, actor, project.ID, "bug")
		requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")
		_, err = createRecordForTest(repo, ctx, actor, project.ID, bugInput, "")
		requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")
	}
	_, err = createRecordForTest(repo, ctx, admin, sibling.ID, bugInput, "")
	must(t, err)
	replayed, err := createRecordForTest(repo, ctx, admin, project.ID, bugInput, "historical-bug")
	must(t, err)
	if replayed.ID != bug.ID {
		t.Fatalf("creation replay lost the original record: %+v", replayed)
	}
	closed := "closed"
	updated, err := updateRecordForTest(repo, ctx, admin, project.ID, bug.ID, store.UpdateRecordInput{Revision: bug.Revision, Status: &closed})
	must(t, err)
	if updated.Status != closed {
		t.Fatalf("existing work lost its pinned workflow: %+v", updated)
	}
	workspace, err := readWorkItemWorkspace(repo, ctx, admin, project.ID)
	must(t, err)
	if !slices.Contains(workspace.Links, link) {
		t.Fatalf("existing relationship disappeared: %+v", workspace.Links)
	}

	source := createRequirement("停用后触发自动化")
	history, err := readWorkItemRecordHistory(repo, ctx, admin, project.ID, source.ID, store.RecordPageQuery{})
	must(t, err)
	if len(history.Items) != 1 || history.Items[0].Type != "work_item.created" {
		t.Fatalf("missing automation source event: %+v", history)
	}
	preview, err := store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.AutomationPreviewInput{EventID: history.Items[0].ID})
	must(t, err)
	if preview.Status != "failed" || preview.ReasonCode != "work_item_type_disabled" {
		t.Fatalf("automation preview ignored disabled type: %+v", preview)
	}
	drainAutomation(t, ctx, repo)
	runs, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 1 || runs.Items[0].Status != "failed" || runs.Items[0].ReasonCode != "work_item_type_disabled" ||
		runs.Items[0].SourceRecordID != source.ID || runs.Items[0].ResultRecordID != "" {
		t.Fatalf("automation created a disabled type or lost a terminal receipt: %+v", runs)
	}

	enabled := publish(false)
	next := adopt(enabled, config.Revision)
	checkSchema(false, next.Revision)
	_, err = createRecordForTest(repo, ctx, app, project.ID, bugInput, "")
	must(t, err)
	resumed := createRequirement("重新启用后触发自动化")
	drainAutomation(t, ctx, repo)
	runs, err = store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 2 || runs.Items[0].Status != "succeeded" || runs.Items[0].SourceRecordID != resumed.ID || runs.Items[0].ResultRecordID == "" {
		t.Fatalf("existing automation did not recover on re-enable: %+v", runs)
	}
}

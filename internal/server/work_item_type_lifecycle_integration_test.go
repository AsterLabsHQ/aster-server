package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestWorkItemTypeLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "配置类型生命周期")
	must(t, err)
	initialDraft := projectfixture.SampleDefinition()
	initialDraft.Revision = 1
	initial := publishAPITestTemplate(t, world, admin, space.ID, initialDraft)
	createProject := func(name string) definitionmodel.Project {
		t.Helper()
		project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID}, initial)
		must(t, err)
		return project
	}
	project, sibling := createProject("控制采用范围"), createProject("固定旧版本")
	scopes := []string{"events:read", openplatformfixture.ApplicationScopeEventsManage, "work_items:read", "work_items:write"}
	install := installAutomationApp(t, world, admin, project, "生命周期联动", "editor", scopes)
	app := issueReviewSubscriber(t, world.OpenPlatform, install, nil)
	subscription, err := world.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, app), openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: install.Installation.ID, ProjectID: project.ID,
		EventTypes: []string{"project.config_published"},
	})
	must(t, err)

	bugInput := workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "停用前创建的缺陷"}
	bug, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, bugInput, "historical-bug")
	must(t, err)
	createRequirement := func(title string) workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "requirement", Title: title, Values: map[string]json.RawMessage{"priority": json.RawMessage(`"urgent"`)},
		}, "")
		must(t, err)
		return record
	}
	anchor := createRequirement("用于保留历史关联的需求")
	link, err := world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateLinkInput{
		RelationID: "issue_requirement", SourceID: bug.ID, TargetID: anchor.ID,
	})
	must(t, err)
	const ruleID = "lifecycle-create"
	_, err = world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, ruleID, automationmodel.AutomationRuleInput{
		Name: "按需求生成缺陷", InstallationID: install.Installation.ID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "requirement"},
		Actions: []automationmodel.AutomationAction{{Kind: "create_record", TypeID: "bug", Title: "自动创建的缺陷"}},
	})
	must(t, err)

	caller := definitionActorForAPITest(t, admin)
	publish := func(disabled bool) configmodel.ProjectTemplateRelease {
		t.Helper()
		current, err := world.Definition.TemplateDraft(ctx, caller, initial.ID)
		must(t, err)
		if current.Definition == nil {
			t.Fatal("fixture template draft is missing its definition")
		}
		configuration := *current.Definition
		for i := range configuration.Types {
			if configuration.Types[i].ID == "bug" {
				configuration.Types[i].Disabled = disabled
			}
		}
		saved, err := world.Definition.SaveTemplateDraft(ctx, caller, initial.ID, configmodel.SaveProjectTemplateDraftInput{
			DraftRevision: current.DraftRevision, Name: current.Name, Description: current.Description, Definition: &configuration,
		})
		must(t, err)
		release, err := world.Definition.PublishTemplateDraft(ctx, caller, initial.ID, configmodel.PublishProjectTemplateDraftInput{
			DraftRevision: saved.DraftRevision,
		})
		must(t, err)
		return release
	}
	checkSchema := func(disabled bool, revision int64) {
		t.Helper()
		schema, err := world.WorkItems.ProjectRecordSchema(ctx, workItemActorForAPITest(t, app), project.ID)
		must(t, err)
		index := slices.IndexFunc(schema.Types, func(kind workitemmodel.RecordSchemaType) bool { return kind.ID == "bug" })
		if index < 0 {
			t.Fatalf("bug type is missing from the application schema: %+v", schema)
		}
		kind := schema.Types[index]
		if schema.ConfigRevision != revision || kind.Disabled != disabled || len(kind.Workflows) != 2 || len(schema.Relations) != 1 {
			t.Fatalf("unexpected app schema and revision: %+v", schema)
		}
	}
	adopt := func(release configmodel.ProjectTemplateRelease, revision int64) configmodel.ProjectConfig {
		t.Helper()
		current, err := world.Definition.ProjectDefinitionDraft(ctx, caller, project.ID)
		must(t, err)
		if release.Definition == nil {
			t.Fatal("released template is missing its definition")
		}
		configuration := *release.Definition
		configuration.Revision = 0
		index := slices.IndexFunc(current.Configuration.Types, func(kind configmodel.ProjectWorkItemType) bool { return kind.ID == "bug" })
		if index < 0 || current.Configuration.Types[index].Disabled == configuration.Types[0].Disabled {
			t.Fatalf("template did not change the bug type availability: %+v", configuration.Types)
		}
		draft, err := world.Definition.SaveProjectDefinitionDraft(ctx, caller, project.ID, configmodel.SaveProjectDefinitionDraftInput{
			Revision: current.Revision, BaseProjectRevision: current.BaseProjectRevision, Configuration: configuration,
		})
		must(t, err)
		preview, err := world.Definition.PreviewProjectDefinitionDraft(ctx, caller, project.ID, configmodel.PreviewProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
		})
		must(t, err)
		var typeChanges []configmodel.ProjectDefinitionPublishChange
		for _, change := range preview.Changes {
			if change.Kind == "type" {
				typeChanges = append(typeChanges, change)
			}
		}
		if preview.BaseProjectRevision != revision || !preview.CanPublish || len(preview.Issues) != 0 ||
			len(typeChanges) != 1 || typeChanges[0].ID != "bug" || typeChanges[0].Action != "updated" {
			t.Fatalf("availability should appear as a single type update: %+v", preview)
		}
		config, err := world.Definition.PublishProjectDefinitionDraft(ctx, caller, project.ID, configmodel.PublishProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
		})
		must(t, err)
		return config
	}

	disabled := publish(true)
	checkSchema(false, 1)
	before, err := world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, app), subscription.ID, openplatformfixture.EventFeedQuery{})
	must(t, err)
	if len(before.Items) != 0 {
		t.Fatalf("publishing a fixture changed a project's active definition: %+v", before)
	}
	config := adopt(disabled, 1)
	checkSchema(true, config.Revision)
	after, err := world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, app), subscription.ID, openplatformfixture.EventFeedQuery{Cursor: before.NextCursor})
	must(t, err)
	if !slices.ContainsFunc(after.Items, func(event eventmodel.SubscriptionEvent) bool {
		return event.Type == "project.config_published" && event.Resource.Revision == config.Revision
	}) {
		t.Fatalf("application subscription did not receive the configuration revision: %+v", after)
	}
	for _, actor := range []testworld.Actor{admin, app} {
		_, err := world.WorkItems.CreateRecordForm(ctx, workItemActorForAPITest(t, actor), project.ID, "bug")
		requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")
		_, err = world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, actor), project.ID, bugInput, "")
		requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")
	}
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), sibling.ID, bugInput, "")
	must(t, err)
	replayed, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, bugInput, "historical-bug")
	must(t, err)
	if replayed.ID != bug.ID {
		t.Fatalf("creation replay lost the original record: %+v", replayed)
	}
	closed := "closed"
	updated, err := world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, bug.ID, workitemtx.UpdateRecordTxInput{Revision: bug.Revision, Status: &closed})
	must(t, err)
	if updated.Status != closed {
		t.Fatalf("existing work lost its pinned workflow: %+v", updated)
	}
	projectRecords, err := world.ProjectRecords(ctx, workItemActorForAPITest(t, admin), project.ID)
	must(t, err)
	projectLinks, err := world.ProjectLinks(ctx, workItemActorForAPITest(t, admin), project.ID, projectRecords)
	must(t, err)
	if !slices.Contains(projectLinks, link) {
		t.Fatalf("existing relationship disappeared: %+v", projectLinks)
	}

	source := createRequirement("停用后触发自动化")
	history, err := world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, admin), project.ID, source.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(history.Items) != 1 || history.Items[0].Type != "work_item.created" {
		t.Fatalf("missing automation source event: %+v", history)
	}
	preview, err := world.Automation.PreviewAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, ruleID, automationmodel.AutomationPreviewInput{EventID: history.Items[0].ID})
	must(t, err)
	if preview.Status != "failed" || preview.ReasonCode != "work_item_type_disabled" {
		t.Fatalf("automation preview ignored disabled type: %+v", preview)
	}
	drainAutomation(t, ctx, world)
	runs, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, ruleID, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 1 || runs.Items[0].Status != "failed" || runs.Items[0].ReasonCode != "work_item_type_disabled" ||
		runs.Items[0].SourceRecordID != source.ID || runs.Items[0].ResultRecordID != "" {
		t.Fatalf("automation created a disabled type or lost a terminal receipt: %+v", runs)
	}

	enabled := publish(false)
	next := adopt(enabled, config.Revision)
	checkSchema(false, next.Revision)
	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, app), project.ID, bugInput, "")
	must(t, err)
	resumed := createRequirement("重新启用后触发自动化")
	drainAutomation(t, ctx, world)
	runs, err = world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, ruleID, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 2 || runs.Items[0].Status != "succeeded" || runs.Items[0].SourceRecordID != resumed.ID || runs.Items[0].ResultRecordID == "" {
		t.Fatalf("existing automation did not recover on re-enable: %+v", runs)
	}
}

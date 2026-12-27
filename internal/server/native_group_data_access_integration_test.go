package server_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestGroupDataReadsWritesAndEventRevocationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	group := func(name string, members ...string) identitybiz.TenantPermissionGroup {
		t.Helper()
		result, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{Name: name, MemberIDs: members})
		must(t, err)
		return result
	}
	shotTeam := group("镜头组权限验收", "zhou", "lin")
	finance := group("财务组权限验收", "zhou", "chen")
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "分组数据权限验收")
	must(t, err)
	config := configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "shot", Key: "shot", Name: "镜头"},
			{ID: "asset", Key: "asset", Name: "资产", IsTask: true, FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "budget"}}},
		},
		Fields: []configmodel.ProjectField{{ID: "budget", Key: "budget", Name: "报价", Kind: "number"}},
	}
	first := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "分组数据权限验收", SpaceID: space.ID}, first)
	must(t, err)
	zhou := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	lin := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	chen := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	for _, member := range []testworld.Actor{zhou, lin, chen} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	credential := installViewFixtureApp(t, repo, admin, project, "分组权限客户应用", "editor", []string{
		openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite,
		openplatformbiz.ApplicationScopeEventsRead, openplatformfixture.ApplicationScopeEventsManage,
	})
	app := issueViewFixtureApp(t, repo, credential, nil)
	subscriptionInput := openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: credential.Installation.ID, ProjectID: project.ID, EventTypes: []string{"work_item.created", "work_item.updated"},
	}
	subscription, err := repo.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, app), subscriptionInput)
	must(t, err)
	createWebhook := func(kind, endpoint string) string {
		t.Helper()
		input := subscriptionInput
		input.EventTypes = []string{kind}
		input.EndpointURL = endpoint
		input.SigningSeed = bytes.Repeat([]byte{0x38}, 32)
		hook, err := repo.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, app), input)
		must(t, err)
		prepared, err := repo.OpenPlatform.PrepareWebhookVerification(ctx, testSubscriptionActor(t, app), hook.ID)
		must(t, err)
		_, err = repo.OpenPlatform.ActivateVerifiedWebhook(ctx, testSubscriptionActor(t, app), prepared)
		must(t, err)
		return hook.ID
	}
	createdWebhookID := createWebhook("work_item.created", "https://events.example.test/group-data-created")
	updatedWebhookID := createWebhook("work_item.updated", "https://events.example.test/group-data-updated")
	create := func(typeID string, assignees ...string) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: typeID, AssigneeIDs: assignees}, "")
		must(t, err)
		return item
	}
	shot, asset := create("shot", "zhou", "chen"), create("asset")
	shotView, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "镜头列表", Visibility: "shared", TypeID: "shot", Mode: "list",
	})
	must(t, err)
	shotViewVisible := func(member testworld.Actor, expected bool) {
		t.Helper()
		views, err := newTestViewsReader(t, db, repo).Views(ctx, member, project.ID)
		must(t, err)
		found := slices.ContainsFunc(views, func(view viewsmodel.SavedView) bool { return view.ID == shotView.ID })
		if found != expected {
			t.Fatalf("saved view visibility for %s = %v, want %v", member.MemberID, found, expected)
		}
		page, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, member), project.ID, workitemquery.RecordQueryInput{ViewID: shotView.ID})
		if !expected {
			requireDomainError(t, err, http.StatusNotFound, "view_not_found")
			return
		}
		must(t, err)
		if len(page.Items) != 1 || page.Items[0].ID != shot.ID {
			t.Fatalf("saved view returned wrong records: %+v", page.Items)
		}
	}
	shotInMyWork := func(member testworld.Actor, expected bool) {
		t.Helper()
		page, err := repo.WorkItemProjects.MyWork(ctx, workItemActorForAPITest(t, member), workitemmodel.MyWorkQuery{
			ProjectIDs: []string{project.ID}, TypeIDs: []string{"shot"}, ByDueDate: true,
		})
		must(t, err)
		found := slices.ContainsFunc(page.Items, func(item workitemmodel.MyWorkItem) bool { return item.Record.ID == shot.ID })
		if !expected && (page.Summary == nil || *page.Summary != (workitemmodel.MyWorkSummary{}) || len(page.DueDates) != 0) {
			t.Fatalf("hidden work contributed to the counts: %+v", page)
		}
		if found != expected {
			t.Fatalf("assigned work visibility for %s = %v, want %v", member.MemberID, found, expected)
		}
	}
	shotViewVisible(chen, true)
	shotInMyWork(chen, true)
	change := func(member testworld.Actor, record workitemmodel.Record, value string) (workitemmodel.Record, error) {
		return updateAPITestRecord(t, repo.WorkItems, ctx, member, project.ID, record.ID, workitemtx.UpdateRecordTxInput{
			Revision: record.Revision, Values: map[string]json.RawMessage{"budget": json.RawMessage(value)},
		})
	}
	asset, err = change(admin, asset, "10")
	must(t, err)
	oldFeed, err := repo.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, app), subscription.ID, openplatformfixture.EventFeedQuery{})
	must(t, err)
	if len(oldFeed.Items) != 3 {
		t.Fatalf("initial project event visibility: %+v", oldFeed.Items)
	}
	leaseEvent := func(subscriptionID, id, kind string) *openplatformfixture.WebhookJob {
		t.Helper()
		job, err := repo.OpenPlatform.LeaseWebhookDelivery(ctx)
		must(t, err)
		if job == nil || job.SubscriptionID != subscriptionID || job.Event.Resource.ID != id || job.Event.Type != kind {
			t.Fatalf("unexpected webhook lease for %s/%s: %+v", id, kind, job)
		}
		return job
	}
	// Two routes let both pre-adoption bodies remain in flight.
	oldShotLease := leaseEvent(createdWebhookID, shot.ID, "work_item.created")
	oldBudgetLease := leaseEvent(updatedWebhookID, asset.ID, "work_item.updated")
	for _, job := range []*openplatformfixture.WebhookJob{oldShotLease, oldBudgetLease} {
		ready, err := repo.OpenPlatform.CheckWebhookDelivery(ctx, *job)
		must(t, err)
		if !ready {
			t.Fatalf("public event cannot be sent before policy adoption: %+v", job.Event)
		}
	}

	draft, err := viewFixtureCurrentDefinition(ctx, repo, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	draft.Types[0].ReadGroupIDs = []string{"unknown-permission-group"}
	// Group references are checked against the project's space when the definition is published.
	invalidTarget, err := repo.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "拒绝未知权限组", SpaceID: space.ID})
	must(t, err)
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), invalidTarget.ID, draft)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_permission_group_references")
	draft.Types[0].ReadGroupIDs = []string{shotTeam.ID}
	draft.Types[0].FieldBindings = []configmodel.ProjectFieldBinding{{FieldID: "budget", DefaultValue: json.RawMessage("80")}}
	draft.Types[1].FieldBindings[0].ReadGroupIDs = []string{finance.ID}
	draft.Types[1].FieldBindings[0].WriteGroupIDs = []string{shotTeam.ID}
	second := publishViewFixtureTemplate(t, repo, admin, space.ID, draft)
	adopted, err := publishViewFixtureTemplateToProject(t, ctx, repo, admin, project.ID, second)
	must(t, err)
	exerciseAuthorizedTemplatePreview(t, repo, admin, zhou, chen, project.ID, space.ID, adopted)
	for _, job := range []*openplatformfixture.WebhookJob{oldShotLease, oldBudgetLease} {
		ready, err := repo.OpenPlatform.CheckWebhookDelivery(ctx, *job)
		must(t, err)
		if ready {
			t.Fatalf("historical webhook still permitted after group policy adoption: %+v", job.Event)
		}
		must(t, repo.OpenPlatform.FinishWebhookDelivery(ctx, *job, openplatformfixture.WebhookDeliveryResult{}))
	}
	assetLease := leaseEvent(createdWebhookID, asset.ID, "work_item.created")
	must(t, repo.OpenPlatform.FinishWebhookDelivery(ctx, *assetLease, openplatformfixture.WebhookDeliveryResult{StatusCode: 204}))
	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, zhou), project.ID, shot.ID)
	must(t, err)
	for _, member := range []testworld.Actor{chen, app} {
		_, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, member), project.ID, shot.ID)
		requireViewStatus(t, err, http.StatusNotFound)
	}
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, chen, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "shot", Title: "越权创建"}, "")
	requireViewStatus(t, err, http.StatusForbidden)
	_, err = repo.Views.CreateView(ctx, viewFixtureActor(t, chen), project.ID, viewsmodel.ViewInput{
		Name: "越权创建", Visibility: "private", TypeID: "shot", Mode: "list",
	})
	requireDomainError(t, err, http.StatusBadRequest, "unknown_view_type")
	shotViewVisible(chen, false)
	shotViewVisible(zhou, true)
	shotInMyWork(chen, false)
	shotInMyWork(zhou, true)
	fieldValue := func(member testworld.Actor, expected string) {
		t.Helper()
		item, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, member), project.ID, asset.ID)
		must(t, err)
		if got := string(item.Values["budget"]); got != expected {
			t.Fatalf("budget projection for %s = %q, want %q", member.MemberID, got, expected)
		}
	}
	fieldValue(zhou, "10")
	fieldValue(chen, "10")
	fieldValue(lin, "")
	fieldValue(app, "")
	for _, member := range []testworld.Actor{chen, lin, app} {
		_, err := change(member, asset, "20")
		requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	}
	asset, err = change(zhou, asset, "20")
	must(t, err)
	for _, member := range []testworld.Actor{zhou, lin, chen, app} {
		catalog, err := repo.WorkItems.ProjectRecordSchema(ctx, workItemActorForAPITest(t, member), project.ID)
		must(t, err)
		hasShot := slices.ContainsFunc(catalog.Types, func(kind workitemmodel.RecordSchemaType) bool { return kind.ID == "shot" })
		hasBudget := slices.ContainsFunc(catalog.Types, func(kind workitemmodel.RecordSchemaType) bool {
			return kind.ID == "asset" && slices.ContainsFunc(kind.Fields, func(field configmodel.Field) bool { return field.ID == "budget" })
		})
		wantShot := member.MemberID == "zhou" || member.MemberID == "lin"
		wantBudget := member.MemberID == "zhou" || member.MemberID == "chen"
		if hasShot != wantShot || hasBudget != wantBudget {
			t.Fatalf("unexpected catalog authorization for %s: %+v", member.MemberID, catalog)
		}
	}
	page, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, chen), project.ID, workitemquery.RecordQueryInput{})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != asset.ID || string(page.Items[0].Values["budget"]) != "20" {
		t.Fatalf("record query did not apply both group boundaries: %+v", page.Items)
	}
	filter := workitemquery.RecordQueryInput{TypeIDs: []string{"asset"},
		Filter: &viewsmodel.RecordQueryFilter{FieldID: "budget", Operator: "eq", Value: json.RawMessage("20")}}
	page, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, lin), project.ID, filter)
	must(t, err)
	if len(page.Items) != 0 {
		t.Fatal("field filter used a value hidden from the caller")
	}
	page, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, chen), project.ID, filter)
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != asset.ID {
		t.Fatal("permitted field filter lost the matching record")
	}
	feed, err := repo.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, app), subscription.ID, openplatformfixture.EventFeedQuery{})
	must(t, err)
	if len(feed.Items) != 1 || feed.Items[0].Resource.ID != asset.ID || feed.Items[0].Type != "work_item.created" {
		t.Fatalf("customer feed exposed restricted history: %+v", feed.Items)
	}
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, finance.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: finance.Name, Revision: finance.Revision, Active: true, MemberIDs: []string{"chen"},
	})
	must(t, err)
	fieldValue(zhou, "")
	_, err = change(zhou, asset, "30")
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, shotTeam.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: shotTeam.Name, Revision: shotTeam.Revision, Active: false, MemberIDs: []string{"zhou", "lin"},
	})
	must(t, err)
	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, zhou), project.ID, shot.ID)
	requireViewStatus(t, err, http.StatusNotFound)
	shotViewVisible(zhou, false)
	shotInMyWork(zhou, false)
}

func exerciseAuthorizedTemplatePreview(t *testing.T, repo *projectfixture.World, admin, allowed, denied testworld.Actor, projectID, spaceID string, config configmodel.ProjectConfig) {
	t.Helper()
	ctx := t.Context()
	for _, actor := range []testworld.Actor{allowed, denied} {
		_, err := repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), spaceID, actor.MemberID, "member")
		must(t, err)
	}
	config.TaskTemplates = []configmodel.TaskTemplate{{
		ID: "shot-prep", Name: "内部镜头工序", ParentTypeID: "shot",
		Items: []configmodel.TaskTemplateItem{{ID: "prep", Title: "内部工序预填标题", TypeID: "asset"}},
	}}
	_, err := repo.Definition.PublishConfig(ctx, definitionActorForAPITest(t, admin), projectID, projectContent(config))
	must(t, err)
	saved, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForAPITest(t, admin), configmodel.CreateTemplateInput{ProjectID: projectID, Name: "按组预览的发布模板"})
	must(t, err)
	preview, err := repo.Definition.TemplateRelease(ctx, definitionActorForAPITest(t, denied), saved.ID, saved.Revision)
	must(t, err)
	containsShot := func(kind configmodel.Type) bool { return kind.ID == "shot" }
	if slices.ContainsFunc(preview.Configuration.Types, containsShot) || len(preview.Configuration.TaskTemplates) != 0 {
		t.Fatal("template preview exposed a restricted type or its task presets")
	}
	create := configmodel.CreateProjectInput{Name: "从受限模板建项", SpaceID: spaceID, TemplateID: saved.ID, TemplateRevision: saved.Revision}
	_, err = repo.Definition.PreviewProjectCreation(ctx, definitionActorForAPITest(t, denied), create)
	requireDomainError(t, err, http.StatusForbidden, "project_template_full_use_forbidden")
	_, err = repo.Definition.CreateProject(ctx, definitionActorForAPITest(t, denied), create)
	requireDomainError(t, err, http.StatusForbidden, "project_template_full_use_forbidden")
	clone, err := repo.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), create)
	must(t, err)
	cloneConfig, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), clone.ID)
	must(t, err)
	if !slices.ContainsFunc(cloneConfig.Types, containsShot) || len(cloneConfig.TaskTemplates) != 1 {
		t.Fatal("authorized template creation lost restricted type or task presets")
	}
	preview, err = repo.Definition.TemplateRelease(ctx, definitionActorForAPITest(t, allowed), saved.ID, saved.Revision)
	must(t, err)
	if !slices.ContainsFunc(preview.Configuration.Types, containsShot) || len(preview.Configuration.TaskTemplates) != 1 {
		t.Fatal("template preview lost definitions visible to the group")
	}
}

package store_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func exerciseGroupDataAccess(t *testing.T, db *sql.DB, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	group := func(name string, members ...string) store.TenantPermissionGroup {
		t.Helper()
		result, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{Name: name, MemberIDs: members})
		must(t, err)
		return result
	}
	shotTeam := group("镜头组权限验收", "zhou", "lin")
	finance := group("财务组权限验收", "zhou", "chen")
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "分组数据权限验收")
	must(t, err)
	config := store.ProjectDefinition{
		Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "shot", Key: "shot", Name: "镜头"},
			{ID: "asset", Key: "asset", Name: "资产", IsTask: true, FieldBindings: []store.ProjectFieldBinding{{FieldID: "budget"}}},
		},
		Fields: []store.ProjectField{{ID: "budget", Key: "budget", Name: "报价", Kind: "number"}},
	}
	first := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "分组数据权限验收", SpaceID: space.ID}, first.Revision)
	must(t, err)
	zhou := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	lin := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	chen := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	for _, member := range []store.Principal{zhou, lin, chen} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	credential := installLinkTestApplication(t, repo, admin, project, "分组权限客户应用", "editor", []string{
		store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite,
		store.ApplicationScopeEventsRead, openplatformfixture.ApplicationScopeEventsManage,
	})
	app := issueEventTestPrincipal(t, repo, credential, nil)
	subscriptionInput := openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: credential.Installation.ID, ProjectID: project.ID, EventTypes: []string{"work_item.created", "work_item.updated"},
	}
	subscription, err := openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(app), subscriptionInput)
	must(t, err)
	subscriptionInput.EndpointURL = "https://events.example.test/group-data"
	subscriptionInput.SigningSeed = bytes.Repeat([]byte{0x38}, 32)
	webhook, err := openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(app), subscriptionInput)
	must(t, err)
	prepared, err := openPlatformTestService(repo).PrepareWebhookVerification(ctx, openPlatformEventActor(app), webhook.ID)
	must(t, err)
	_, err = openPlatformTestService(repo).ActivateVerifiedWebhook(ctx, openPlatformEventActor(app), prepared)
	must(t, err)
	create := func(typeID string, assignees ...string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: typeID, Title: typeID, AssigneeIDs: assignees}, "")
		must(t, err)
		return item
	}
	shot, asset := create("shot", "zhou", "chen"), create("asset")
	shotView, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: "镜头列表", Visibility: "shared", TypeID: "shot", Mode: "list",
	})
	must(t, err)
	shotViewVisible := func(member store.Principal, expected bool) {
		t.Helper()
		views, err := newTestViewsReader(t, db, repo).Views(ctx, member, project.ID)
		must(t, err)
		found := slices.ContainsFunc(views, func(view store.SavedView) bool { return view.ID == shotView.ID })
		if found != expected {
			t.Fatalf("saved view visibility for %s = %v, want %v", member.MemberID, found, expected)
		}
		page, err := queryRecords(repo, ctx, member, project.ID, store.RecordQueryInput{ViewID: shotView.ID})
		if !expected {
			requireDomainError(t, err, http.StatusNotFound, "view_not_found")
			return
		}
		must(t, err)
		if len(page.Items) != 1 || page.Items[0].ID != shot.ID {
			t.Fatalf("saved view returned wrong records: %+v", page.Items)
		}
	}
	shotInMyWork := func(member store.Principal, expected bool) {
		t.Helper()
		page, err := readWorkItemMyWork(repo, ctx, member, store.MyWorkQuery{})
		must(t, err)
		found := slices.ContainsFunc(page.Items, func(item store.MyWorkItem) bool { return item.Record.ID == shot.ID })
		if found != expected {
			t.Fatalf("assigned work visibility for %s = %v, want %v", member.MemberID, found, expected)
		}
	}
	shotViewVisible(chen, true)
	shotInMyWork(chen, true)
	change := func(member store.Principal, record store.Record, value string) (store.Record, error) {
		return updateRecordForTest(repo, ctx, member, project.ID, record.ID, store.UpdateRecordInput{
			Revision: record.Revision, Values: map[string]json.RawMessage{"budget": json.RawMessage(value)},
		})
	}
	asset, err = change(admin, asset, "10")
	must(t, err)
	oldFeed, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(app), subscription.ID, openplatformfixture.EventFeedQuery{})
	must(t, err)
	if len(oldFeed.Items) != 3 {
		t.Fatalf("initial project event visibility: %+v", oldFeed.Items)
	}
	leaseEvent := func(id, kind string) *openplatformfixture.WebhookJob {
		t.Helper()
		job, err := openPlatformTestService(repo).LeaseWebhookDelivery(ctx)
		must(t, err)
		if job == nil || job.SubscriptionID != webhook.ID || job.Event.Resource.ID != id || job.Event.Type != kind {
			t.Fatalf("unexpected webhook lease for %s/%s: %+v", id, kind, job)
		}
		return job
	}
	oldShotLease := leaseEvent(shot.ID, "work_item.created")
	assetLease := leaseEvent(asset.ID, "work_item.created")
	must(t, openPlatformTestService(repo).FinishWebhookDelivery(ctx, *assetLease, openplatformfixture.WebhookDeliveryResult{StatusCode: 204}))
	oldBudgetLease := leaseEvent(asset.ID, "work_item.updated")
	for _, job := range []*openplatformfixture.WebhookJob{oldShotLease, oldBudgetLease} {
		ready, err := openPlatformTestService(repo).CheckWebhookDelivery(ctx, *job)
		must(t, err)
		if !ready {
			t.Fatalf("public event cannot be sent before policy adoption: %+v", job.Event)
		}
	}

	draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	draft.Types[0].ReadGroupIDs = []string{"unknown-permission-group"}
	draft, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
	must(t, err)
	// Group references are checked against the project's space when the definition is published.
	invalidTarget, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{Name: "拒绝未知权限组", SpaceID: space.ID})
	must(t, err)
	_, err = publishProjectDefinition(ctx, repo, admin, invalidTarget.ID, draft)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_permission_group_references")
	draft.Types[0].ReadGroupIDs = []string{shotTeam.ID}
	draft.Types[0].FieldBindings = []store.ProjectFieldBinding{{FieldID: "budget", DefaultValue: json.RawMessage("80")}}
	draft.Types[1].FieldBindings[0].ReadGroupIDs = []string{finance.ID}
	draft.Types[1].FieldBindings[0].WriteGroupIDs = []string{shotTeam.ID}
	second := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	adopted, err := publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, 1, second.Revision)
	must(t, err)
	exerciseAuthorizedTemplatePreview(t, repo, admin, zhou, chen, project.ID, space.ID, adopted)
	for _, job := range []*openplatformfixture.WebhookJob{oldShotLease, oldBudgetLease} {
		ready, err := openPlatformTestService(repo).CheckWebhookDelivery(ctx, *job)
		must(t, err)
		if ready {
			t.Fatalf("historical webhook still permitted after group policy adoption: %+v", job.Event)
		}
	}
	_, err = readWorkItemRecord(repo, ctx, zhou, project.ID, shot.ID)
	must(t, err)
	for _, member := range []store.Principal{chen, app} {
		_, err := readWorkItemRecord(repo, ctx, member, project.ID, shot.ID)
		requireStatus(t, err, http.StatusNotFound)
	}
	_, err = createRecordForTest(repo, ctx, chen, project.ID, store.CreateRecordInput{TypeID: "shot", Title: "越权创建"}, "")
	requireStatus(t, err, http.StatusForbidden)
	_, err = viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(chen), project.ID, store.ViewInput{
		Name: "越权创建", Visibility: "private", TypeID: "shot", Mode: "list",
	})
	requireDomainError(t, err, http.StatusBadRequest, "unknown_view_type")
	shotViewVisible(chen, false)
	shotViewVisible(zhou, true)
	shotInMyWork(chen, false)
	shotInMyWork(zhou, true)
	fieldValue := func(member store.Principal, expected string) {
		t.Helper()
		item, err := readWorkItemRecord(repo, ctx, member, project.ID, asset.ID)
		must(t, err)
		if got := string(item.Values["budget"]); got != expected {
			t.Fatalf("budget projection for %s = %q, want %q", member.MemberID, got, expected)
		}
	}
	fieldValue(zhou, "10")
	fieldValue(chen, "10")
	fieldValue(lin, "")
	fieldValue(app, "")
	for _, member := range []store.Principal{chen, lin, app} {
		_, err := change(member, asset, "20")
		requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	}
	asset, err = change(zhou, asset, "20")
	must(t, err)
	for _, member := range []store.Principal{zhou, lin, chen, app} {
		catalog, err := readWorkItemProjectRecordSchema(repo, ctx, member, project.ID)
		must(t, err)
		hasShot := slices.ContainsFunc(catalog.Types, func(kind store.RecordSchemaType) bool { return kind.ID == "shot" })
		hasBudget := slices.ContainsFunc(catalog.Types, func(kind store.RecordSchemaType) bool {
			return kind.ID == "asset" && slices.ContainsFunc(kind.Fields, func(field store.Field) bool { return field.ID == "budget" })
		})
		wantShot := member.MemberID == "zhou" || member.MemberID == "lin"
		wantBudget := member.MemberID == "zhou" || member.MemberID == "chen"
		if hasShot != wantShot || hasBudget != wantBudget {
			t.Fatalf("unexpected catalog authorization for %s: %+v", member.MemberID, catalog)
		}
	}
	page, err := queryRecords(repo, ctx, chen, project.ID, store.RecordQueryInput{})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != asset.ID || string(page.Items[0].Values["budget"]) != "20" {
		t.Fatalf("record query did not apply both group boundaries: %+v", page.Items)
	}
	filter := store.RecordQueryInput{TypeIDs: []string{"asset"},
		Filter: &store.RecordQueryFilter{FieldID: "budget", Operator: "eq", Value: json.RawMessage("20")}}
	page, err = queryRecords(repo, ctx, lin, project.ID, filter)
	must(t, err)
	if len(page.Items) != 0 {
		t.Fatal("field filter used a value hidden from the caller")
	}
	page, err = queryRecords(repo, ctx, chen, project.ID, filter)
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != asset.ID {
		t.Fatal("permitted field filter lost the matching record")
	}
	feed, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(app), subscription.ID, openplatformfixture.EventFeedQuery{})
	must(t, err)
	if len(feed.Items) != 1 || feed.Items[0].Resource.ID != asset.ID || feed.Items[0].Type != "work_item.created" {
		t.Fatalf("customer feed exposed restricted history: %+v", feed.Items)
	}
	_, err = identityServiceForTest(repo).UpdateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, finance.ID, store.UpdateTenantPermissionGroupInput{
		Name: finance.Name, Revision: finance.Revision, Active: true, MemberIDs: []string{"chen"},
	})
	must(t, err)
	fieldValue(zhou, "")
	_, err = change(zhou, asset, "30")
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	_, err = identityServiceForTest(repo).UpdateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, shotTeam.ID, store.UpdateTenantPermissionGroupInput{
		Name: shotTeam.Name, Revision: shotTeam.Revision, Active: false, MemberIDs: []string{"zhou", "lin"},
	})
	must(t, err)
	_, err = readWorkItemRecord(repo, ctx, zhou, project.ID, shot.ID)
	requireStatus(t, err, http.StatusNotFound)
	shotViewVisible(zhou, false)
	shotInMyWork(zhou, false)
}

func exerciseAuthorizedTemplatePreview(t *testing.T, repo *store.Store, admin, allowed, denied store.Principal, projectID, spaceID string, config store.ProjectConfig) {
	t.Helper()
	ctx := t.Context()
	for _, actor := range []store.Principal{allowed, denied} {
		_, err := definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), spaceID, actor.MemberID, "member")
		must(t, err)
	}
	config.TaskTemplates = []store.TaskTemplate{{
		ID: "shot-prep", Name: "内部镜头工序", ParentTypeID: "shot",
		Items: []store.TaskTemplateItem{{ID: "prep", Title: "内部工序预填标题", TypeID: "asset"}},
	}}
	_, err := definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), projectID, projectContent(config))
	must(t, err)
	saved, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{ProjectID: projectID, Name: "按组预览的发布模板"})
	must(t, err)
	preview, err := definitionServiceForTest(repo).TemplateRelease(ctx, definitionActorForTest(denied), saved.ID, saved.Revision)
	must(t, err)
	containsShot := func(kind store.Type) bool { return kind.ID == "shot" }
	if slices.ContainsFunc(preview.Configuration.Types, containsShot) || len(preview.Configuration.TaskTemplates) != 0 {
		t.Fatal("template preview exposed a restricted type or its task presets")
	}
	create := store.CreateProjectInput{Name: "从受限模板建项", SpaceID: spaceID, TemplateID: saved.ID, TemplateRevision: saved.Revision}
	_, err = definitionServiceForTest(repo).PreviewProjectCreation(ctx, definitionActorForTest(denied), create)
	requireDomainError(t, err, http.StatusForbidden, "project_template_full_use_forbidden")
	_, err = definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(denied), create)
	requireDomainError(t, err, http.StatusForbidden, "project_template_full_use_forbidden")
	clone, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), create)
	must(t, err)
	cloneConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), clone.ID)
	must(t, err)
	if !slices.ContainsFunc(cloneConfig.Types, containsShot) || len(cloneConfig.TaskTemplates) != 1 {
		t.Fatal("authorized template creation lost restricted type or task presets")
	}
	preview, err = definitionServiceForTest(repo).TemplateRelease(ctx, definitionActorForTest(allowed), saved.ID, saved.Revision)
	must(t, err)
	if !slices.ContainsFunc(preview.Configuration.Types, containsShot) || len(preview.Configuration.TaskTemplates) != 1 {
		t.Fatal("template preview lost definitions visible to the group")
	}
}

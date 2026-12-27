package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectVisibilityLifecycleOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "project-visibility"}
	project, err := viewFixtureProject(t, repo, ctx, owner, configmodel.CreateProjectInput{Name: "Lifecycle project", TemplateID: "software"})
	must(t, err)
	server := memberTestHandler(t, repo, owner, api.Config{})
	send := func(method, path, body string, status int, output any) {
		t.Helper()
		request := httptest.NewRequest(method, "/open/v1"+path, strings.NewReader(body))
		if body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, response.Code, status, response.Body)
		}
		if output != nil {
			must(t, json.Unmarshal(response.Body.Bytes(), output))
		}
	}

	credential := installViewFixtureApp(t, repo, owner, project, "Lifecycle app", "editor", []string{
		openplatformbiz.ApplicationScopeProjectsRead, openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite,
		openplatformbiz.ApplicationScopeEventsRead, openplatformfixture.ApplicationScopeEventsManage,
	})
	app := issueViewFixtureApp(t, repo, credential, nil)
	subscription, err := repo.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, app), openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: credential.Installation.ID, ProjectID: project.ID,
		EventTypes: []string{"work_item.created"}, EndpointURL: "https://example.com/ones-hook", SigningSeed: make([]byte, 32),
	})
	must(t, err)
	prepared, err := repo.OpenPlatform.PrepareWebhookVerification(ctx, testSubscriptionActor(t, app), subscription.ID)
	must(t, err)
	subscription, err = repo.OpenPlatform.ActivateVerifiedWebhook(ctx, testSubscriptionActor(t, app), prepared)
	must(t, err)
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "Pinned work"}, "")
	must(t, err)
	job, err := repo.OpenPlatform.LeaseWebhookDelivery(ctx)
	must(t, err)
	if job == nil || job.SubscriptionID != subscription.ID {
		t.Fatalf("expected a leased event for the active project: %+v", job)
	}
	assertListed := func(actor testworld.Actor, want bool) {
		t.Helper()
		projects, err := repo.Definition.Projects(ctx, definitionActorForAPITest(t, actor))
		must(t, err)
		found := slices.ContainsFunc(projects, func(item definitionmodel.Project) bool { return item.ID == project.ID })
		if found != want {
			t.Fatalf("unexpected project visibility (application=%t): %+v", actor.IsApplication(), projects)
		}
	}
	for _, actor := range []testworld.Actor{owner, app} {
		assertListed(actor, true)
		_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, workitemquery.RecordQueryInput{})
		must(t, err)
	}

	var initial definitionfixture.ProjectRecycleBinEntry
	send(http.MethodGet, "/projects/"+project.ID+"/lifecycle", "", http.StatusOK, &initial)
	if initial.ID != project.ID || initial.Revision != project.LifecycleRevision || initial.DeletedAt != nil {
		t.Fatalf("invalid initial lifecycle metadata: %+v", initial)
	}
	deletePath := "/projects/" + project.ID + "?revision=" + strconv.FormatInt(project.LifecycleRevision, 10)
	send(http.MethodDelete, deletePath+"&revision=2", "", http.StatusBadRequest, nil)
	var deleted definitionfixture.ProjectRecycleBinEntry
	send(http.MethodDelete, deletePath, "", http.StatusOK, &deleted)
	if deleted.ID != project.ID || deleted.Revision != project.LifecycleRevision+1 || deleted.DeletedAt == nil || deleted.DeletedByMemberID != owner.MemberID {
		t.Fatalf("incorrect project tombstone or lifecycle revision: %+v", deleted)
	}
	const recyclePath = "/projects/recycle-bin"
	var bin definitionfixture.ProjectRecycleBinPage
	send(http.MethodGet, recyclePath+"?limit=1", "", http.StatusOK, &bin)
	if len(bin.Items) != 1 || bin.Items[0].ID != project.ID || bin.Items[0].Revision != deleted.Revision {
		t.Fatalf("project not visible in the authorized recycle bin: %+v", bin)
	}
	_, err = repo.WorkItems.Workspace(ctx, workItemActorForAPITest(t, owner), project.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	for _, actor := range []testworld.Actor{owner, app} {
		assertListed(actor, false)
		_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, workitemquery.RecordQueryInput{})
		requireDomainError(t, err, http.StatusNotFound, "project_not_found")
		_, err = createAPITestRecord(t, repo.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "Blocked write"}, "")
		requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	}
	grants, err := repo.OpenPlatform.ApplicationProjectGrants(ctx, identityTestSubject(t, owner), credential.Installation.ID)
	must(t, err)
	if len(grants) != 0 {
		t.Fatalf("application grant catalog exposed a deleted project: %+v", grants)
	}
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, owner), owner.RequestID, credential.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.OpenPlatform.EventSubscriptions(ctx, testSubscriptionActor(t, app), project.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, app), subscription.ID, openplatformfixture.EventFeedQuery{Cursor: subscription.StartCursor})
	requireDomainError(t, err, http.StatusNotFound, "event_subscription_not_found")
	canSend, err := repo.OpenPlatform.CheckWebhookDelivery(ctx, *job)
	must(t, err)
	if canSend {
		t.Fatal("a previously leased event could start sending after project recycle")
	}
	must(t, repo.OpenPlatform.FinishWebhookDelivery(ctx, *job, openplatformfixture.WebhookDeliveryResult{}))
	var deliveryStatus string
	must(t, db.QueryRowContext(ctx, `SELECT status FROM event_webhook_deliveries
		WHERE (tenant_id, subscription_id, id) = ($1, $2, $3)`, job.TenantID, job.SubscriptionID, job.ID).Scan(&deliveryStatus))
	if deliveryStatus != "leased" {
		t.Fatalf("project recycle discarded delivery history or retry state: %q", deliveryStatus)
	}
	paused, err := repo.OpenPlatform.LeaseWebhookDelivery(ctx)
	must(t, err)
	if paused != nil {
		t.Fatalf("recycled project yielded a new outbound action: %+v", paused)
	}

	var restored definitionfixture.ProjectRecycleBinEntry
	restoreInput := `{"revision":` + strconv.FormatInt(deleted.Revision, 10) + `}`
	send(http.MethodPost, recyclePath+"/"+project.ID+":restore", restoreInput, http.StatusOK, &restored)
	if restored.ID != project.ID || restored.Revision != deleted.Revision+1 || restored.DeletedAt != nil || restored.DeletedByMemberID != "" {
		t.Fatalf("project restoration returned stale deletion metadata: %+v", restored)
	}
	assertListed(owner, true)
	assertListed(app, true)
	records, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, app), project.ID, workitemquery.RecordQueryInput{})
	must(t, err)
	if len(records.Items) != 1 || records.Items[0].Title != "Pinned work" {
		t.Fatalf("project lifecycle did not preserve exactly the prior data: %+v", records.Items)
	}
	feed, err := repo.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, app), subscription.ID, openplatformfixture.EventFeedQuery{Cursor: subscription.StartCursor})
	must(t, err)
	if len(feed.Items) != 1 || feed.Items[0].ID != job.Event.ID {
		t.Fatalf("restoration changed the subscribed event history: %+v", feed)
	}
	canSend, err = repo.OpenPlatform.CheckWebhookDelivery(ctx, *job)
	must(t, err)
	if !canSend {
		t.Fatal("the original delivery was not retained through restoration")
	}
	must(t, repo.OpenPlatform.FinishWebhookDelivery(ctx, *job, openplatformfixture.WebhookDeliveryResult{StatusCode: http.StatusOK}))
}

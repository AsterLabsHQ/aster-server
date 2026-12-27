package server_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
	webhookbiz "github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestReviewIssueEventAndHistoryPrivacyOnPostgres(t *testing.T) {
	const eventType = "work_item.review_issue_raised"
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	project, err := createAPITestProjectInOwnSpace(t, repo, admin, configmodel.CreateProjectInput{Name: "Review issue signals"})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	scopes := []string{openplatformbiz.ApplicationScopeEventsRead, openplatformbiz.ApplicationScopeEventsManage}
	app, err := repo.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformbiz.CreateApplicationInput{Name: "Review issue subscriptions", Visibility: "private", Scopes: scopes})
	must(t, err)
	credential, err := repo.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformbiz.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	subscriber := issueReviewSubscriber(t, repo.OpenPlatform, credential, nil)
	config := projectfixture.ReviewElementDefinition()
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "problem", Key: "problem", Name: "Problem"})
	config.Relations = []configmodel.Relation{{ID: "issues", Name: "Has issue", ReverseName: "Raised in", SourceTypeID: "requirement", TargetTypeID: "problem"}}
	config.Workflows[0].NodeFlow.Nodes[0].Issues = &configmodel.ProjectNodeReviewIssues{TypeID: "problem", RelationID: "issues", BlockCompletion: "open_issues"}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, config)
	must(t, err)
	subscription, err := repo.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, subscriber), openplatformbiz.CreateEventSubscriptionInput{
		InstallationID: credential.Installation.ID, ProjectID: project.ID, EventTypes: []string{eventType},
	})
	must(t, err)

	webhook := privacyWebhook(t, repo, subscriber, openplatformbiz.CreateEventSubscriptionInput{
		InstallationID: credential.Installation.ID, ProjectID: project.ID, EventTypes: []string{eventType},
	})
	raise := func(title string, attach bool) (string, string) {
		t.Helper()
		source, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "requirement", Title: title, RoleAssignments: map[string][]string{"pm": {admin.MemberID}},
		}, "")
		must(t, err)
		input := reviewmodel.RaiseRecordReviewIssueInput{Revision: reviewNodeFixture(t, repo, admin, project.ID, source.ID, "review").RaiseReviewIssueRevision, Attempt: 1, Title: "Sensitive finding"}
		if attach {
			must(t, db.QueryRowContext(ctx, `SELECT deliverable_id FROM record_plan_generated_deliverables
				WHERE (tenant_id,project_id,source_id,binding_id)=($1,$2,$3,'ux')`, admin.TenantID, project.ID, source.ID).Scan(&input.ElementRecordID))
		}
		raised, err := repo.Reviews.RaiseRecordReviewIssue(ctx, reviewTestActor(t, admin), project.ID, source.ID, "review", input)
		must(t, err)
		return source.ID, raised.Issue.RecordID
	}
	feed := func() []eventmodel.SubscriptionEvent {
		t.Helper()
		page, err := repo.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, subscriber), subscription.ID, openplatformbiz.EventFeedQuery{Cursor: subscription.StartCursor})
		must(t, err)
		return page.Items
	}
	publishPrivacy := func(visibility string, restricted bool) {
		t.Helper()
		_, err := editAPITestProjectDefinition(t, repo, admin, project.ID, func(draft *configmodel.ProjectDefinition) {
			draft.Types[2].Visibility = visibility
			draft.Workflows[0].NodeFlow.Nodes[0].Restricted = restricted
		})
		must(t, err)
	}
	history := func(actor testworld.Actor, sourceID string) json.RawMessage {
		t.Helper()
		page, err := repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, actor), project.ID, sourceID, workitemmodel.RecordPageQuery{})
		must(t, err)
		index := slices.IndexFunc(page.Items, func(entry workitemmodel.RecordHistoryEntry) bool { return entry.Type == eventType })
		if index < 0 {
			t.Fatalf("issue history missing for %s", sourceID)
		}
		return page.Items[index].Data
	}

	publicSource, publicIssue := raise("Public source review", true)
	if items := feed(); len(items) != 1 || items[0].Resource.ID != publicSource || len(items[0].Data) != 3 ||
		string(items[0].Data["issueRecordId"]) != `"`+publicIssue+`"` || items[0].Data["elementRecordId"] != nil {
		t.Fatalf("public issue signal was not projected with exact identifiers: %+v", items)
	}
	if data := history(viewer, publicSource); !bytes.Contains(data, []byte(publicIssue)) || bytes.Contains(data, []byte("elementRecordId")) {
		t.Fatalf("unexpected public issue history: %s", data)
	}
	publishPrivacy("participants", false)
	if items := feed(); len(items) != 0 {
		t.Fatalf("a currently private issue was retained in the feed: %+v", items)
	}
	privateSource, privateIssue := raise("Private issue review", false)
	if data := history(viewer, privateSource); bytes.Contains(data, []byte(privateIssue)) || !bytes.Contains(data, []byte(`"nodeId":"review"`)) {
		t.Fatalf("viewer learned a private issue identifier: %s", data)
	}
	publishPrivacy("project", true)
	restrictedSource, restrictedIssue := raise("Restricted node review", false)
	if data := history(viewer, restrictedSource); string(data) != "{}" {
		t.Fatalf("viewer learned a restricted node or issue identifier: %s", data)
	}
	if data := history(admin, restrictedSource); !bytes.Contains(data, []byte(restrictedIssue)) {
		t.Fatalf("administrator lost the restricted issue history: %s", data)
	}
	publishPrivacy("project", false)
	if items := feed(); len(items) != 1 || items[0].Resource.ID != publicSource {
		t.Fatalf("an initially private issue or restricted node escaped its emit snapshot: %+v", items)
	}

	job, err := repo.OpenPlatform.LeaseWebhookDelivery(ctx)
	must(t, err)
	if job == nil || job.Event.Resource.ID != publicSource {
		t.Fatal("expected the public issue delivery")
	}
	must(t, repo.OpenPlatform.FinishWebhookDelivery(ctx, *job, webhookbiz.DeliveryResult{StatusCode: 400}))
	retypeReviewSource(t, db, admin.TenantID, project.ID, publicSource)
	_, err = repo.OpenPlatform.ReplayWebhookDelivery(ctx, testSubscriptionActor(t, subscriber), webhook.ID, job.ID)
	requireDomainError(t, err, 404, "webhook_delivery_not_found")
	fresh, _ := raise("New public source", false)
	page, err := repo.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, subscriber), subscription.ID,
		openplatformbiz.EventFeedQuery{Cursor: subscription.StartCursor, Limit: 1})
	must(t, err)
	if page.HasMore || len(page.Items) != 1 || page.Items[0].Resource.ID != fresh {
		t.Fatalf("origin-ineligible issue affected pagination: %+v", page)
	}
}

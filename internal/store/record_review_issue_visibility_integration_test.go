package store_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
	"ones.local/backend/internal/testworld/reviewfixture"
)

func TestReviewIssueEventAndHistoryPrivacyOnPostgres(t *testing.T) {
	const eventType = "work_item.review_issue_raised"
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "Review issue signals"})
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	scopes := []string{store.ApplicationScopeEventsRead, openplatformfixture.ApplicationScopeEventsManage}
	app, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "Review issue subscriptions", Visibility: "private", Scopes: scopes})
	must(t, err)
	credential, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, project.ID, "viewer")
	must(t, err)
	subscriber := issueEventTestPrincipal(t, repo, credential, nil)
	config := reviewElementConfiguration()
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "problem", Key: "problem", Name: "Problem"})
	config.Relations = []store.Relation{{ID: "issues", Name: "Has issue", ReverseName: "Raised in", SourceTypeID: "requirement", TargetTypeID: "problem"}}
	config.Workflows[0].NodeFlow.Nodes[0].Issues = &store.ProjectNodeReviewIssues{TypeID: "problem", RelationID: "issues", BlockCompletion: "open_issues"}
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, config)
	must(t, err)
	subscription, err := openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(subscriber), openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: credential.Installation.ID, ProjectID: project.ID, EventTypes: []string{eventType},
	})
	must(t, err)

	raise := func(title string, attach bool) (string, string) {
		t.Helper()
		source, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: "requirement", Title: title, RoleAssignments: map[string][]string{"pm": {admin.MemberID}},
		}, "")
		must(t, err)
		input := reviewfixture.RaiseRecordReviewIssueInput{Revision: reviewNodeFixture(t, repo, admin, project.ID, source.ID, "review").RaiseReviewIssueRevision, Attempt: 1, Title: "Sensitive finding"}
		if attach {
			must(t, db.QueryRowContext(ctx, `SELECT deliverable_id FROM record_plan_generated_deliverables
				WHERE (tenant_id,project_id,source_id,binding_id)=($1,$2,$3,'ux')`, admin.TenantID, project.ID, source.ID).Scan(&input.ElementRecordID))
		}
		raised, err := store.ReviewForTest(repo).RaiseRecordReviewIssue(ctx, admin, project.ID, source.ID, "review", input)
		must(t, err)
		return source.ID, raised.Issue.RecordID
	}
	feed := func() []eventkit.SubscriptionEvent {
		t.Helper()
		page, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(subscriber), subscription.ID, openplatformfixture.EventFeedQuery{Cursor: subscription.StartCursor})
		must(t, err)
		return page.Items
	}
	publishPrivacy := func(visibility string, restricted bool) {
		t.Helper()
		_, err := editProjectDefinition(ctx, repo, admin, project.ID, func(draft *store.ProjectDefinition) {
			draft.Types[2].Visibility = visibility
			draft.Workflows[0].NodeFlow.Nodes[0].Restricted = restricted
		})
		must(t, err)
	}
	history := func(actor store.Principal, sourceID string) json.RawMessage {
		t.Helper()
		page, err := readWorkItemRecordHistory(repo, ctx, actor, project.ID, sourceID, store.RecordPageQuery{})
		must(t, err)
		index := slices.IndexFunc(page.Items, func(entry store.RecordHistoryEntry) bool { return entry.Type == eventType })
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
}

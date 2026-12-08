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

func TestReviewElementEventsAndHistoryVisibilityOnPostgres(t *testing.T) {
	const added = "work_item.review_element_added"
	const trimmed = "work_item.review_element_trimmed"
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := []string{store.ApplicationScopeEventsRead, openplatformfixture.ApplicationScopeEventsManage}
	app, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "Review subscriptions", Visibility: "private", Scopes: scopes})
	must(t, err)
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "Review signals"})
	must(t, err)
	credential, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, project.ID, "viewer")
	must(t, err)
	subscriber := issueEventTestPrincipal(t, repo, credential, nil)
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	config := reviewElementConfiguration()
	config.ReviewElements = []store.ProjectReviewElementDefinition{
		{Key: "initial", Title: "Initial checklist", TargetTypeID: "element", Trimmable: true},
		{Key: "extra", Title: "Extra checklist", TargetTypeID: "element", Trimmable: true},
	}
	config.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables.Generate = []store.ProjectPlanDeliverableGeneration{
		{ID: "initial", ElementKey: "initial"},
	}
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, config)
	must(t, err)
	subscription, err := openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(subscriber), openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: credential.Installation.ID, ProjectID: project.ID, EventTypes: []string{added, trimmed},
	})
	must(t, err)
	create := func(title string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: "requirement", Title: title, RoleAssignments: map[string][]string{"pm": {admin.MemberID}},
		}, "")
		must(t, err)
		return record
	}
	add := func(source store.Record) store.RecordNodeFlow {
		t.Helper()
		flow, err := store.ReviewForTest(repo).AddRecordReviewElement(ctx, admin, project.ID, source.ID, "review",
			reviewfixture.AddRecordReviewElementInput{Revision: reviewNodeFixture(t, repo, admin, project.ID, source.ID, "review").AddReviewElementRevision, Attempt: 1, ElementKey: "extra"})
		must(t, err)
		return flow
	}
	feed := func() []eventkit.SubscriptionEvent {
		t.Helper()
		result, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(subscriber), subscription.ID,
			openplatformfixture.EventFeedQuery{Cursor: subscription.StartCursor})
		must(t, err)
		return result.Items
	}
	stageVisibility := func(visibility string, restricted bool) {
		t.Helper()
		_, err := editProjectDefinition(ctx, repo, admin, project.ID, func(draft *store.ProjectDefinition) {
			draft.Types[1].Visibility = visibility
			draft.Workflows[0].NodeFlow.Nodes[0].Restricted = restricted
		})
		must(t, err)
	}
	projection := func(actor store.Principal, recordID, eventType string) json.RawMessage {
		t.Helper()
		history, err := readWorkItemRecordHistory(repo, ctx, actor, project.ID, recordID, store.RecordPageQuery{})
		must(t, err)
		index := slices.IndexFunc(history.Items, func(item store.RecordHistoryEntry) bool { return item.Type == eventType })
		if index < 0 {
			t.Fatalf("missing %s history for %s", eventType, recordID)
		}
		return history.Items[index].Data
	}

	source := create("Public review")
	var child string
	must(t, db.QueryRowContext(ctx, `SELECT deliverable_id FROM record_plan_generated_deliverables
		WHERE (tenant_id,project_id,source_id,element_key)=($1,$2,$3,'initial')`, admin.TenantID, project.ID, source.ID).Scan(&child))
	flow := add(source)
	_, err = store.ReviewForTest(repo).TrimRecordReviewElement(ctx, admin, project.ID, source.ID, "review",
		reviewfixture.TrimRecordReviewElementInput{Revision: requireNodeState(t, flow, "review", "active").TrimReviewElementRevision, Attempt: 1, DeliverableID: child})
	must(t, err)
	results := feed()
	if len(results) != 2 || results[0].Type != added || results[1].Type != trimmed || len(results[0].Data) != 3 ||
		string(results[1].Data["deliverableId"]) != `"`+child+`"` || results[1].Resource.ID != source.ID {
		t.Fatalf("public review signals were not projected: %+v", results)
	}
	if entry := projection(viewer, source.ID, trimmed); bytes.Contains(entry, []byte(child)) || !bytes.Contains(entry, []byte(`"nodeId":"review"`)) {
		t.Fatalf("viewer learned the recycle-bin child: %s", entry)
	}
	if entry := projection(admin, source.ID, trimmed); !bytes.Contains(entry, []byte(child)) {
		t.Fatalf("administrator could not read the recycle-bin child: %s", entry)
	}
	stageVisibility("participants", false)
	if results := feed(); len(results) != 0 {
		t.Fatalf("public subscription retained a newly private child: %+v", results)
	}
	private := create("Private element review")
	add(private)
	if entry := projection(viewer, private.ID, added); bytes.Contains(entry, []byte(`"deliverableId"`)) {
		t.Fatalf("viewer learned the private live child: %s", entry)
	}
	stageVisibility("project", true)
	restricted := create("Restricted node review")
	add(restricted)
	if entry := projection(viewer, restricted.ID, added); string(entry) != "{}" {
		t.Fatalf("viewer learned IDs from a restricted node: %s", entry)
	}
	if entry := projection(admin, restricted.ID, added); !bytes.Contains(entry, []byte(`"deliverableId"`)) {
		t.Fatalf("administrator could not read the restricted node history: %s", entry)
	}
	stageVisibility("project", false)
	if results := feed(); len(results) != 2 || results[0].Resource.ID != source.ID || results[1].Resource.ID != source.ID {
		t.Fatalf("a private or restricted event escaped its emission-time snapshot: %+v", results)
	}
}

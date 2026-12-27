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
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestReviewElementEventsAndHistoryVisibilityOnPostgres(t *testing.T) {
	const added = "work_item.review_element_added"
	const trimmed = "work_item.review_element_trimmed"
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := []string{openplatformbiz.ApplicationScopeEventsRead, openplatformbiz.ApplicationScopeEventsManage}
	app, err := repo.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformbiz.CreateApplicationInput{Name: "Review subscriptions", Visibility: "private", Scopes: scopes})
	must(t, err)
	project, err := createAPITestProjectInOwnSpace(t, repo, admin, configmodel.CreateProjectInput{Name: "Review signals"})
	must(t, err)
	credential, err := repo.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformbiz.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	subscriber := issueReviewSubscriber(t, repo.OpenPlatform, credential, nil)
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	assignee := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, assignee.MemberID, "editor")
	must(t, err)
	config := projectfixture.ReviewElementDefinition()
	config.ReviewElements = []configmodel.ProjectReviewElementDefinition{
		{Key: "initial", Title: "Initial checklist", TargetTypeID: "element", Trimmable: true},
		{Key: "extra", Title: "Extra checklist", TargetTypeID: "element", Trimmable: true},
	}
	config.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables.Generate = []configmodel.ProjectPlanDeliverableGeneration{
		{ID: "initial", ElementKey: "initial"},
	}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, config)
	must(t, err)
	subscription, err := repo.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, subscriber), openplatformbiz.CreateEventSubscriptionInput{
		InstallationID: credential.Installation.ID, ProjectID: project.ID, EventTypes: []string{added, trimmed},
	})
	must(t, err)
	create := func(title string) workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "requirement", Title: title, RoleAssignments: map[string][]string{"pm": {admin.MemberID}},
		}, "")
		must(t, err)
		return record
	}
	add := func(source workitemmodel.Record) configmodel.RecordNodeFlow {
		t.Helper()
		flow, err := decodeReviewNodeFlow(repo.Reviews.AddRecordReviewElement(ctx, reviewTestActor(t, admin), project.ID, source.ID, "review",
			reviewmodel.AddRecordReviewElementInput{Revision: reviewNodeFixture(t, repo, admin, project.ID, source.ID, "review").AddReviewElementRevision, Attempt: 1, ElementKey: "extra"}))
		must(t, err)
		return flow
	}
	feed := func() []eventmodel.SubscriptionEvent {
		t.Helper()
		result, err := repo.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, subscriber), subscription.ID,
			openplatformbiz.EventFeedQuery{Cursor: subscription.StartCursor})
		must(t, err)
		return result.Items
	}
	stageVisibility := func(visibility string, restricted bool) {
		t.Helper()
		_, err := editAPITestProjectDefinition(t, repo, admin, project.ID, func(draft *configmodel.ProjectDefinition) {
			draft.Types[1].Visibility = visibility
			draft.Workflows[0].NodeFlow.Nodes[0].Restricted = restricted
		})
		must(t, err)
	}
	projection := func(actor testworld.Actor, recordID, eventType string) json.RawMessage {
		t.Helper()
		history, err := repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, actor), project.ID, recordID, workitemmodel.RecordPageQuery{})
		must(t, err)
		index := slices.IndexFunc(history.Items, func(item workitemmodel.RecordHistoryEntry) bool { return item.Type == eventType })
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
	_, err = repo.Reviews.TrimRecordReviewElement(ctx, reviewTestActor(t, admin), project.ID, source.ID, "review",
		reviewmodel.TrimRecordReviewElementInput{Revision: requireNodeState(t, flow, "review", "active").TrimReviewElementRevision, Attempt: 1, DeliverableID: child})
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
	restricted, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "requirement", Title: "Restricted node review", RoleAssignments: map[string][]string{"pm": {assignee.MemberID}},
	}, "")
	must(t, err)
	add(restricted)
	if entry := projection(viewer, restricted.ID, added); string(entry) != "{}" {
		t.Fatalf("viewer learned IDs from a restricted node: %s", entry)
	}
	if entry := projection(assignee, restricted.ID, added); !bytes.Contains(entry, []byte(`"deliverableId"`)) {
		t.Fatalf("restricted node assignee could not read the restricted node history: %s", entry)
	}
	if entry := projection(admin, restricted.ID, added); !bytes.Contains(entry, []byte(`"deliverableId"`)) {
		t.Fatalf("administrator could not read the restricted node history: %s", entry)
	}
	// Node lifecycle events stay visible because GET /node-flow exposes them to work item readers.
	if entry := projection(viewer, restricted.ID, "work_item.node_activated"); string(entry) != `{"attempt":1,"nodeId":"review","workflowId":"requirement-review"}` {
		t.Fatalf("viewer lost node_activated data visible in node-flow: %s", entry)
	}
	stageVisibility("project", false)
	if results := feed(); len(results) != 2 || results[0].Resource.ID != source.ID || results[1].Resource.ID != source.ID {
		t.Fatalf("a private or restricted event escaped its emission-time snapshot: %+v", results)
	}
}

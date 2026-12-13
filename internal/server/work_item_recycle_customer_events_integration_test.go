package server_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestWorkItemRecycleCustomerEventsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "internal-recycle-event-request"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "回收站客户事件空间")
	must(t, err)
	const publicType, privateType = "event-public", "event-private"
	const title, secret = "recycle-secret-title", "recycle-secret-value"
	const deletedEvent, recoveredEvent = "work_item.deleted", "work_item.recovered"
	const deletedField, recoveredField = "deletedAt", "previousDeletedAt"
	draft := configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: publicType, Key: publicType, Name: "客户可见", Visibility: "project",
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "restricted"}, {FieldID: "note"}},
				VisibilityRules: []configmodel.WorkItemVisibilityRule{{ID: "internal", Name: "限内部参与人", Match: "all", Participants: true,
					Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: "restricted", Operator: "equals", Value: json.RawMessage(`true`)}}}}},
			{ID: privateType, Key: privateType, Name: "仅工作项参与人", Visibility: "participants"},
		},
		Fields: []configmodel.ProjectField{{ID: "restricted", Key: "restricted", Name: "受限", Kind: "boolean"},
			{ID: "note", Key: "note", Name: "内容", Kind: "text"}},
	}
	release := publishAPITestTemplate(t, world, admin, space.ID, draft)
	createProject := func(name string) definitionmodel.Project {
		t.Helper()
		project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID}, release)
		must(t, err)
		return project
	}
	project := createProject("回收客户事件项目")
	sibling := createProject("有同一个应用授权的兄弟项目")
	scopes := []string{openplatformbiz.ApplicationScopeEventsRead, openplatformfixture.ApplicationScopeEventsManage}
	credential := installViewFixtureApp(t, world, admin, project, "生命周期事件应用", "viewer", scopes)
	_, err = world.OpenPlatform.SetApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, sibling.ID, "viewer")
	must(t, err)
	app := issueViewFixtureApp(t, world, credential, nil)
	input := openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: credential.Installation.ID, ProjectID: project.ID, EventTypes: []string{deletedEvent, recoveredEvent},
	}
	subscription, err := world.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, app), input)
	must(t, err)
	input.EndpointURL = "https://events.example.test/work-item-recycle"
	input.SigningSeed = bytes.Repeat([]byte{0x35}, 32)
	webhook, err := world.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, app), input)
	must(t, err)
	prepared, err := world.OpenPlatform.PrepareWebhookVerification(ctx, testSubscriptionActor(t, app), webhook.ID)
	must(t, err)
	_, err = world.OpenPlatform.ActivateVerifiedWebhook(ctx, testSubscriptionActor(t, app), prepared)
	must(t, err)
	foreign := otherTenantAdmin(t, db)
	foreignProject, err := createAPITestProjectInOwnSpace(t, world, foreign, configmodel.CreateProjectInput{Name: "外部租户事件项目", TemplateID: "content"})
	must(t, err)
	foreignCredential := installViewFixtureApp(t, world, foreign, foreignProject, "外部租户应用", "viewer", scopes)
	foreignApp := issueViewFixtureApp(t, world, foreignCredential, nil)
	_, err = world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, foreignApp), subscription.ID, openplatformfixture.EventFeedQuery{})
	requireStatus(t, err, http.StatusNotFound)

	create := func(projectID, typeID string, restricted bool) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: title}
		if typeID == publicType {
			flag := json.RawMessage(`false`)
			if restricted {
				flag = json.RawMessage(`true`)
			}
			input.Values = map[string]json.RawMessage{"restricted": flag, "note": json.RawMessage(`"` + secret + `"`)}
		}
		record, err := createAPITestRecord(t, world.WorkItems, ctx, admin, projectID, input, "")
		must(t, err)
		return record
	}
	page := func(cursor string) openplatformfixture.EventFeedPage {
		t.Helper()
		result, err := world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, app), subscription.ID, openplatformfixture.EventFeedQuery{Cursor: cursor})
		must(t, err)
		if result.HasMore {
			t.Fatalf("fixture only expects a single page of lifecycle events: %+v", result)
		}
		return result
	}
	assertEvent := func(event eventmodel.SubscriptionEvent, record workitemmodel.Record, kind, field string, timestamp time.Time) {
		t.Helper()
		if event.Type != kind || event.SchemaVersion != 1 || event.TenantID != admin.TenantID || event.ProjectID != project.ID ||
			event.Resource.Type != "work_item" || event.Resource.ID != record.ID || event.Resource.Revision != 0 ||
			len(event.Data) != 1 || event.OccurredAt.IsZero() || event.ID == "" {
			t.Fatalf("wrong public work item lifecycle envelope: %+v", event)
		}
		var value time.Time
		must(t, json.Unmarshal(event.Data[field], &value))
		if !value.Equal(timestamp) {
			t.Fatalf("event %s has %s, want %s", kind, value, timestamp)
		}
		wire, err := json.Marshal(event)
		must(t, err)
		for _, forbidden := range []string{title, secret, `"note"`, `"revision"`, `"memberId"`, `"deletedByMemberId"`, admin.MemberID, admin.RequestID} {
			if bytes.Contains(wire, []byte(forbidden)) {
				t.Fatalf("public lifecycle event leaked %q: %s", forbidden, wire)
			}
		}
	}
	assertSnapshot := func(record workitemmodel.Record, eventType string, visible bool) {
		t.Helper()
		var rawVisible, hasSnapshot bool
		must(t, db.QueryRowContext(ctx, `SELECT o.customer_visible,o.customer_payload IS NOT NULL
			FROM audit_events a JOIN event_outbox o ON o.event_id=a.id AND (o.tenant_id,o.project_id)=(a.tenant_id,a.project_id)
			WHERE (a.tenant_id,a.project_id,a.resource_id,a.event_type)=($1,$2,$3,$4)`,
			admin.TenantID, project.ID, record.ID, eventType).Scan(&rawVisible, &hasSnapshot))
		if rawVisible != visible || hasSnapshot != visible {
			t.Fatalf("wrong write-time snapshot for %s/%s: visibility=%v snapshot=%v", record.ID, eventType, rawVisible, hasSnapshot)
		}
	}
	claim := func(fromFeed eventmodel.SubscriptionEvent) *openplatformfixture.WebhookJob {
		t.Helper()
		job, err := world.OpenPlatform.LeaseWebhookDelivery(ctx)
		must(t, err)
		if job == nil || job.SubscriptionID != webhook.ID || job.Event.ID != fromFeed.ID {
			t.Fatalf("webhook did not deliver the same ordered event as pull: %+v", job)
		}
		want, err := json.Marshal(fromFeed)
		must(t, err)
		got, err := json.Marshal(job.Event)
		must(t, err)
		if !bytes.Equal(got, want) {
			t.Fatalf("pull and webhook projected different lifecycle payloads: %s versus %s", want, got)
		}
		ready, err := world.OpenPlatform.CheckWebhookDelivery(ctx, *job)
		must(t, err)
		if !ready {
			t.Fatalf("authorized lifecycle event did not pass pre-send validation: %+v", job.Event)
		}
		return job
	}
	finish := func(job *openplatformfixture.WebhookJob) {
		t.Helper()
		must(t, world.OpenPlatform.FinishWebhookDelivery(ctx, *job, openplatformfixture.WebhookDeliveryResult{StatusCode: http.StatusNoContent}))
	}

	public := create(project.ID, publicType, false)
	private := create(project.ID, privateType, false)
	conditional := create(project.ID, publicType, true)
	becomesPublic := create(project.ID, privateType, false)
	other := create(sibling.ID, publicType, false)
	for _, record := range []workitemmodel.Record{public, private, conditional, becomesPublic} {
		must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, lifecycleFixtureRevision(t, world, admin, project.ID, record.ID)))
		assertSnapshot(record, deletedEvent, record.ID == public.ID)
	}
	must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), sibling.ID, other.ID, lifecycleFixtureRevision(t, world, admin, sibling.ID, other.ID)))
	for _, record := range []workitemmodel.Record{private, conditional} {
		_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, recycleFixtureRevision(t, world, admin, project.ID, record.ID))
		must(t, err)
		assertSnapshot(record, recoveredEvent, false)
	}
	legacy := create(project.ID, publicType, false)
	must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, legacy.ID, lifecycleFixtureRevision(t, world, admin, project.ID, legacy.ID)))
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, legacy.ID, recycleFixtureRevision(t, world, admin, project.ID, legacy.ID))
	must(t, err)
	changed, err := db.ExecContext(ctx, `UPDATE event_outbox SET customer_visible=true,customer_payload=NULL
		WHERE (tenant_id,project_id)=($1,$2) AND payload #>> '{resource,id}'=$3 AND event_type=ANY($4::text[])`,
		admin.TenantID, project.ID, legacy.ID, []string{deletedEvent, recoveredEvent})
	must(t, err)
	if count, err := changed.RowsAffected(); err != nil || count != 2 {
		t.Fatalf("fixture expected two legacy lifecycle envelopes without a customer snapshot: %d, %v", count, err)
	}
	_, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, public.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	bin, err := world.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	deletion := slices.IndexFunc(bin.Items, func(item workitemfixture.RecordRecycleBinEntry) bool { return item.ID == public.ID })
	if deletion < 0 {
		t.Fatalf("fixture did not create a tombstone: %+v", bin)
	}
	deletedAt := bin.Items[deletion].DeletedAt
	first := page("")
	if len(first.Items) != 1 {
		t.Fatalf("scope or write-time visibility leaked an event: %+v", first.Items)
	}
	assertEvent(first.Items[0], public, deletedEvent, deletedField, deletedAt)
	finish(claim(first.Items[0]))
	unexpected, err := world.OpenPlatform.LeaseWebhookDelivery(ctx)
	must(t, err)
	if unexpected != nil {
		t.Fatalf("webhook fell back to an internal or legacy lifecycle envelope: %+v", unexpected.Event)
	}

	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, public.ID, recycleFixtureRevision(t, world, admin, project.ID, public.ID))
	must(t, err)
	assertSnapshot(public, recoveredEvent, true)
	second := page(first.NextCursor)
	if len(second.Items) != 1 {
		t.Fatalf("recovery did not advance the event cursor exactly once: %+v", second.Items)
	}
	assertEvent(second.Items[0], public, recoveredEvent, recoveredField, deletedAt)
	finish(claim(second.Items[0]))
	if both := page(""); len(both.Items) != 2 || both.Items[0].ID != first.Items[0].ID || both.Items[1].ID != second.Items[0].ID {
		t.Fatalf("recovery lost the published lifecycle order: %+v", both.Items)
	}

	revocable := create(project.ID, publicType, false)
	must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, revocable.ID, lifecycleFixtureRevision(t, world, admin, project.ID, revocable.ID)))
	beforeTightening := page(second.NextCursor)
	if len(beforeTightening.Items) != 1 || beforeTightening.Items[0].Resource.ID != revocable.ID || beforeTightening.Items[0].Type != deletedEvent {
		t.Fatalf("expected another public tombstone event before policy changes: %+v", beforeTightening.Items)
	}
	leased := claim(beforeTightening.Items[0])
	liveDraft, err := world.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	if liveDraft.BaseProjectRevision != 1 {
		t.Fatalf("expected first project publication, got %d", liveDraft.BaseProjectRevision)
	}
	currentDraft := liveDraft.Configuration
	for i := range currentDraft.Types {
		switch currentDraft.Types[i].ID {
		case publicType:
			currentDraft.Types[i].Visibility = "participants"
		case privateType:
			currentDraft.Types[i].Visibility = "project"
		}
	}
	_, err = publishAPITestDefinition(ctx, world.Definition, definitionActorForAPITest(t, admin), project.ID, currentDraft)
	must(t, err)
	if redacted := page(""); len(redacted.Items) != 0 {
		t.Fatalf("policy change exposed private-at-write events or retained now-private events: %+v", redacted.Items)
	}
	ready, err := world.OpenPlatform.CheckWebhookDelivery(ctx, *leased)
	must(t, err)
	if ready {
		t.Fatal("current type visibility did not revoke a deletion lease while the item was still tombstoned")
	}
	finish(leased)
	assertSnapshot(revocable, deletedEvent, true)

	newPublic, err := world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, becomesPublic.ID, recycleFixtureRevision(t, world, admin, project.ID, becomesPublic.ID))
	must(t, err)
	final := page("")
	if len(final.Items) != 1 {
		t.Fatalf("restored item should emit only a newly authorized event: %+v", final.Items)
	}
	assertEvent(final.Items[0], becomesPublic, recoveredEvent, recoveredField, newPublic.DeletedAt)
	assertSnapshot(becomesPublic, deletedEvent, false)
	assertSnapshot(becomesPublic, recoveredEvent, true)
	lastJob := claim(final.Items[0])
	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, project.ID))
	_, err = world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, app), subscription.ID, openplatformfixture.EventFeedQuery{})
	requireDomainError(t, err, http.StatusGone, "event_subscription_revoked")
	ready, err = world.OpenPlatform.CheckWebhookDelivery(ctx, *lastJob)
	must(t, err)
	if ready {
		t.Fatal("a leased lifecycle event was deliverable after its project authorization was revoked")
	}
	finish(lastJob)
}

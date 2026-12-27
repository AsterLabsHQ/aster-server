package server_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	deliveries "github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCustomerEventPrivacyOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "外发事件可见性验证")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Fields = append(config.Fields,
		configmodel.ProjectField{ID: "public-note", Key: "public-note", Name: "公开字段", Kind: "text"},
		configmodel.ProjectField{ID: "secret-note", Key: "secret-note", Name: "受限字段", Kind: "text"},
	)
	config.Types[0].FieldBindings = append(config.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "public-note"},
		configmodel.ProjectFieldBinding{FieldID: "secret-note", ReadRoleIDs: []string{"qa"}},
	)
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "hidden-parent", Key: "hidden-parent", Name: "初始参与人可见", Visibility: "participants"},
		configmodel.ProjectWorkItemType{ID: "public-parent", Key: "public-parent", Name: "初始项目可见", Visibility: "project"},
		configmodel.ProjectWorkItemType{ID: "privacy-task", Key: "privacy-task", Name: "公开子任务", IsTask: true},
	)
	v1 := publishAPITestTemplate(t, world, admin, space.ID, config)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{
		Name: "外发事件可见性验证", SpaceID: space.ID}, v1)
	must(t, err)
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := []string{openplatformbiz.ApplicationScopeEventsRead, openplatformbiz.ApplicationScopeEventsManage}
	app, err := world.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformbiz.CreateApplicationInput{Name: "外发验证应用", Visibility: "private", Scopes: scopes})
	must(t, err)
	installed, err := world.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformbiz.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installed.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	application := issueEventTestPrincipal(t, world, installed, nil)
	input := openplatformbiz.CreateEventSubscriptionInput{InstallationID: installed.Installation.ID, ProjectID: project.ID,
		EventTypes: []string{"work_item.created", "work_item.updated"}}
	pull, err := world.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, application), input)
	must(t, err)
	input.EndpointURL = "https://events.example.test/privacy"
	input.SigningSeed = bytes.Repeat([]byte{0x42}, 32)
	webhook, err := world.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, application), input)
	must(t, err)
	prepared, err := world.OpenPlatform.PrepareWebhookVerification(ctx, testSubscriptionActor(t, application), webhook.ID)
	must(t, err)
	_, err = world.OpenPlatform.ActivateVerifiedWebhook(ctx, testSubscriptionActor(t, application), prepared)
	must(t, err)
	create := func(typeID, ownerID string) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: typeID, OwnerID: ownerID}, "")
		must(t, err)
		return item
	}
	initiallyPrivate := create("hidden-parent", "")
	initiallyPublic := create("public-parent", "")
	childOfPrivate := create("privacy-task", initiallyPrivate.ID)
	childOfPublic := create("privacy-task", initiallyPublic.ID)
	changed := create("delivery", "")
	secretOnly, err := updateAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, changed.ID, workitemtx.UpdateRecordTxInput{Revision: changed.Revision,
		Values: map[string]json.RawMessage{"secret-note": json.RawMessage(`"first restricted edit"`)}})
	must(t, err)
	title := "同时修改标题、公开字段和受限字段"
	mixed, err := updateAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, changed.ID, workitemtx.UpdateRecordTxInput{Revision: secretOnly.Revision, Title: &title,
		Values: map[string]json.RawMessage{"public-note": json.RawMessage(`"public edit"`), "secret-note": json.RawMessage(`"second restricted edit"`)}})
	must(t, err)

	assertPrivateOutbox := func(t *testing.T, item workitemmodel.Record, eventType, hiddenField string) string {
		t.Helper()
		var eventID string
		var visible, hasSnapshot, hasRawHiddenField bool
		must(t, db.QueryRowContext(ctx, `SELECT event_id, customer_visible, customer_payload IS NOT NULL,
			COALESCE(payload #> '{data,fieldIds}' ? $6::text, false) FROM event_outbox
			WHERE tenant_id = $1 AND project_id = $2 AND event_type = $3 AND payload #>> '{resource,id}' = $4
			AND (payload #>> '{resource,revision}')::bigint = $5`,
			admin.TenantID, project.ID, eventType, item.ID, item.Revision, hiddenField).Scan(&eventID, &visible, &hasSnapshot, &hasRawHiddenField))
		if visible || hasSnapshot || hasRawHiddenField != (hiddenField != "") {
			t.Fatalf("private event did not preserve internal representation while suppressing public delivery: %s/%s", item.ID, eventType)
		}
		return eventID
	}
	assertPrivateOutbox(t, initiallyPrivate, "work_item.created", "")
	secretOnlyEventID := assertPrivateOutbox(t, secretOnly, "work_item.updated", "secret-note")
	page, err := world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, application), pull.ID, openplatformbiz.EventFeedQuery{})
	must(t, err)
	if len(page.Items) != 5 || page.HasMore {
		t.Fatalf("unexpected public event list before access changes: %+v", page)
	}
	beforeTail := page.NextCursor
	publicEvents := make(map[string]eventmodel.SubscriptionEvent)
	for _, item := range page.Items {
		publicEvents[item.Resource.ID+item.Type] = item
	}
	if _, leaks := publicEvents[childOfPrivate.ID+"work_item.created"].Data["ownerId"]; leaks {
		t.Fatal("public child event disclosed its participant-only parent")
	}
	if owner := publicEvents[childOfPublic.ID+"work_item.created"].Data["ownerId"]; string(owner) != `"`+initiallyPublic.ID+`"` {
		t.Fatalf("public child event lost a visible owner: %s", owner)
	}
	update := publicEvents[changed.ID+"work_item.updated"]
	if update.Resource.Revision != 0 || string(update.Data["fieldIds"]) != `["public-note"]` {
		t.Fatalf("public update did not keep only the visible field change: %+v", update)
	}
	_, err = db.ExecContext(ctx, `UPDATE records SET deleted_at=now(),deleted_by_member_id=$4
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, initiallyPublic.ID, admin.MemberID)
	must(t, err)
	deletedPage, err := world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, application), pull.ID, openplatformbiz.EventFeedQuery{})
	must(t, err)
	if len(deletedPage.Items) != 4 {
		t.Fatalf("expected only the deleted work item's previous event to disappear: %+v", deletedPage.Items)
	}
	for _, event := range deletedPage.Items {
		if event.Resource.ID == initiallyPublic.ID || len(event.Data["ownerId"]) > 0 {
			t.Fatalf("historical event disclosed a deleted work item: %+v", event)
		}
	}
	_, err = db.ExecContext(ctx, `UPDATE records SET deleted_at=NULL,deleted_by_member_id=NULL
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, initiallyPublic.ID)
	must(t, err)

	claim := func(item workitemmodel.Record, eventType string) *openplatform.WebhookJob {
		t.Helper()
		job, err := world.OpenPlatform.LeaseWebhookDelivery(ctx)
		must(t, err)
		if job == nil || job.SubscriptionID != webhook.ID || job.Event.Resource.ID != item.ID || job.Event.Type != eventType {
			t.Fatalf("webhook did not match the visible, ordered pull event: %s/%s", item.ID, eventType)
		}
		return job
	}
	failed := claim(initiallyPublic, "work_item.created")
	must(t, world.OpenPlatform.FinishWebhookDelivery(ctx, *failed, deliveries.DeliveryResult{StatusCode: 410}))
	for _, item := range []workitemmodel.Record{childOfPrivate, childOfPublic, changed} {
		job := claim(item, "work_item.created")
		want, err := json.Marshal(publicEvents[item.ID+"work_item.created"])
		must(t, err)
		got, err := json.Marshal(job.Event)
		must(t, err)
		if !bytes.Equal(got, want) {
			t.Fatal("pull and webhook projected different creation metadata")
		}
		must(t, world.OpenPlatform.FinishWebhookDelivery(ctx, *job, deliveries.DeliveryResult{StatusCode: 204}))
	}
	oldLease := claim(mixed, "work_item.updated")
	feedBody, err := json.Marshal(update)
	must(t, err)
	leasedBody, err := json.Marshal(oldLease.Event)
	must(t, err)
	if !bytes.Equal(feedBody, leasedBody) {
		t.Fatal("pull and webhook exposed different update envelopes")
	}
	ready, err := world.OpenPlatform.CheckWebhookDelivery(ctx, *oldLease)
	must(t, err)
	if !ready || string(oldLease.Event.Data["fieldIds"]) != `["public-note"]` {
		t.Fatal("pre-change lease did not carry the currently public field")
	}
	suppressedTail := create("public-parent", "")

	for i := range config.Types {
		kind := &config.Types[i]
		switch kind.ID {
		case "hidden-parent":
			kind.Visibility = "project"
		case "public-parent":
			kind.Visibility = "participants"
		case "delivery":
			for j := range kind.FieldBindings {
				binding := &kind.FieldBindings[j]
				switch binding.FieldID {
				case "secret-note":
					binding.ReadRoleIDs = nil
				case "public-note":
					binding.ReadRoleIDs = []string{"qa"}
				}
			}
		}
	}
	v2 := publishAPITestTemplate(t, world, admin, space.ID, config)
	_, err = publishViewFixtureTemplateToProject(t, ctx, world, admin, project.ID, v2)
	must(t, err)
	processedTail, err := world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, application), pull.ID, openplatformbiz.EventFeedQuery{Cursor: beforeTail})
	must(t, err)
	if len(processedTail.Items) != 0 || processedTail.HasMore {
		t.Fatalf("filtered tail generated an event or continuation: %+v", processedTail)
	}
	page, err = world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, application), pull.ID, openplatformbiz.EventFeedQuery{})
	must(t, err)
	if len(page.Items) != 4 || slices.ContainsFunc(page.Items, func(event eventmodel.SubscriptionEvent) bool {
		return event.Resource.ID == initiallyPrivate.ID || event.Resource.ID == initiallyPublic.ID || event.ID == secretOnlyEventID
	}) {
		t.Fatalf("current policy or historical suppression was lost after adopting a new release: %+v", page.Items)
	}
	for _, event := range page.Items {
		if event.Type == "work_item.updated" && (string(event.Data["fieldIds"]) != `[]` || string(event.Data["titleChanged"]) != "true") {
			t.Fatalf("current policy leaked a changed hidden field or recovered a redacted field: %+v", event.Data)
		}
		if _, leaks := event.Data["ownerId"]; leaks {
			t.Fatal("parent relationship leaked after scope changes")
		}
	}
	ready, err = world.OpenPlatform.CheckWebhookDelivery(ctx, *oldLease)
	must(t, err)
	if ready {
		t.Fatal("a leased payload still exposes metadata after field permissions tightened")
	}
	_, err = world.OpenPlatform.ReplayWebhookDelivery(ctx, testSubscriptionActor(t, application), webhook.ID, failed.ID)
	requireDomainError(t, err, http.StatusNotFound, "webhook_delivery_not_found")
	diagnostics, err := world.OpenPlatform.WebhookDeliveries(ctx, testSubscriptionActor(t, application), webhook.ID, openplatformbiz.WebhookDeliveryQuery{})
	must(t, err)
	if len(diagnostics.Items) != 4 || slices.ContainsFunc(diagnostics.Items, func(item openplatformbiz.WebhookDelivery) bool { return item.ID == failed.ID }) {
		t.Fatalf("delivery diagnostics included a now-participant-only item: %+v", diagnostics.Items)
	}
	firstDelivery, err := world.OpenPlatform.WebhookDeliveries(ctx, testSubscriptionActor(t, application), webhook.ID, openplatformbiz.WebhookDeliveryQuery{Limit: 1})
	must(t, err)
	if len(firstDelivery.Items) != 1 || firstDelivery.NextCursor == "" || firstDelivery.Items[0].ID != diagnostics.Items[0].ID {
		t.Fatalf("delivery history did not return its newest item and continuation: %+v", firstDelivery)
	}
	remainingDeliveries, err := world.OpenPlatform.WebhookDeliveries(ctx, testSubscriptionActor(t, application), webhook.ID, openplatformbiz.WebhookDeliveryQuery{Cursor: firstDelivery.NextCursor})
	must(t, err)
	if len(remainingDeliveries.Items) != 3 || remainingDeliveries.NextCursor != "" || remainingDeliveries.Items[0].ID != diagnostics.Items[1].ID {
		t.Fatalf("delivery continuation did not preserve descending order: %+v", remainingDeliveries)
	}
	rawCursor, err := base64.RawURLEncoding.DecodeString(firstDelivery.NextCursor)
	must(t, err)
	rawCursor[len(rawCursor)-1] ^= 1
	untrustedPosition := base64.RawURLEncoding.EncodeToString(rawCursor)
	_, err = world.OpenPlatform.WebhookDeliveries(ctx, testSubscriptionActor(t, application), webhook.ID, openplatformbiz.WebhookDeliveryQuery{Cursor: untrustedPosition})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = db.ExecContext(ctx, `UPDATE event_webhook_deliveries SET lease_expires_at = clock_timestamp() - interval '1 second'
		WHERE tenant_id = $1 AND subscription_id = $2 AND id = $3`, admin.TenantID, webhook.ID, oldLease.ID)
	must(t, err)
	revisedLease := claim(mixed, "work_item.updated")
	ready, err = world.OpenPlatform.CheckWebhookDelivery(ctx, *revisedLease)
	must(t, err)
	if !ready || revisedLease.ID != oldLease.ID || revisedLease.Attempt != oldLease.Attempt+1 || string(revisedLease.Event.Data["fieldIds"]) != `[]` {
		t.Fatal("re-leasing did not preserve delivery identity with the newly redacted body")
	}
	must(t, world.OpenPlatform.FinishWebhookDelivery(ctx, *revisedLease, deliveries.DeliveryResult{StatusCode: 204}))
	newPublic := create("hidden-parent", "")
	page, err = world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, application), pull.ID, openplatformbiz.EventFeedQuery{Cursor: page.NextCursor})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].Resource.ID != newPublic.ID {
		t.Fatalf("new public events did not resume when the type became visible: %+v", page.Items)
	}
	for i := range config.Types {
		if config.Types[i].ID == "public-parent" {
			config.Types[i].Visibility = "project"
		}
	}
	v3 := publishAPITestTemplate(t, world, admin, space.ID, config)
	_, err = publishViewFixtureTemplateToProject(t, ctx, world, admin, project.ID, v3)
	must(t, err)
	afterTail, err := world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, application), pull.ID, openplatformbiz.EventFeedQuery{Cursor: processedTail.NextCursor})
	must(t, err)
	if len(afterTail.Items) != 2 || afterTail.HasMore || afterTail.Items[0].Resource.ID != suppressedTail.ID ||
		afterTail.Items[1].Resource.ID != newPublic.ID {
		t.Fatalf("empty poll skipped events that became visible above the delivered position: %+v", afterTail.Items)
	}
	unadvanced, err := world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, application), pull.ID, openplatformbiz.EventFeedQuery{Cursor: beforeTail})
	must(t, err)
	if len(unadvanced.Items) != 2 || unadvanced.Items[0].Resource.ID != suppressedTail.ID || unadvanced.Items[1].Resource.ID != newPublic.ID {
		t.Fatalf("original cursor should still observe the now-public events above its position: %+v", unadvanced.Items)
	}

	item := create("delivery", "")
	t.Run("public updates straddling a hidden edit have the same body", func(t *testing.T) {
		updateNote := func(revision int64, field, value string) workitemmodel.Record {
			t.Helper()
			result, err := updateAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: revision,
				Values: map[string]json.RawMessage{field: json.RawMessage(value)}})
			must(t, err)
			return result
		}
		before := updateNote(item.Revision, "secret-note", `"first public value"`)
		hidden := updateNote(before.Revision, "public-note", `"one hidden edit"`)
		after := updateNote(hidden.Revision, "secret-note", `"second public value"`)
		hiddenID := assertPrivateOutbox(t, hidden, "work_item.updated", "public-note")
		paired, err := world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, application), pull.ID, openplatformbiz.EventFeedQuery{Cursor: unadvanced.NextCursor})
		must(t, err)
		if len(paired.Items) != 3 || paired.HasMore || paired.Items[0].Resource.ID != item.ID || paired.Items[0].Type != "work_item.created" {
			t.Fatalf("expected a creation and two public updates: %+v", paired)
		}
		first, last := paired.Items[1], paired.Items[2]
		if first.ID == last.ID || first.ID == hiddenID || last.ID == hiddenID || first.Type != "work_item.updated" || last.Type != first.Type ||
			first.Resource.ID != item.ID || last.Resource.ID != item.ID || string(first.Data["fieldIds"]) != `["secret-note"]` {
			t.Fatalf("unexpected public comparison events: %+v %+v", first, last)
		}
		wantRevisions := []int64{before.Revision, after.Revision}
		for i, event := range []eventmodel.SubscriptionEvent{first, last} {
			var rawRevision int64
			must(t, db.QueryRowContext(ctx, `SELECT (payload #>> '{resource,revision}')::bigint
				FROM event_outbox WHERE (tenant_id, project_id, event_id)=($1,$2,$3)`,
				admin.TenantID, project.ID, event.ID).Scan(&rawRevision))
			if want := wantRevisions[i]; rawRevision != want {
				t.Fatalf("internal event revision = %d, want %d", rawRevision, want)
			}
		}
		if after.Revision != before.Revision+2 {
			t.Fatal("the hidden write must separate the internal revisions")
		}
		// Each update has its own event identity and occurrence time.
		last.ID, last.OccurredAt = first.ID, first.OccurredAt
		beforeBody, err := json.Marshal(first)
		must(t, err)
		afterBody, err := json.Marshal(last)
		must(t, err)
		if bytes.Contains(beforeBody, []byte(`"revision"`)) || !bytes.Equal(beforeBody, afterBody) {
			t.Fatalf("public updates exposed different record chronology: %s / %s", beforeBody, afterBody)
		}
	})
}

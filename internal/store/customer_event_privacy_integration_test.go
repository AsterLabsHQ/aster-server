package store_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseCustomerEventPrivacy(t *testing.T, db *sql.DB, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := repo.CreateSpace(ctx, admin, "外发事件可见性验证")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Fields = append(config.Fields,
		store.ProjectField{ID: "public-note", Key: "public-note", Name: "公开字段", Kind: "text"},
		store.ProjectField{ID: "secret-note", Key: "secret-note", Name: "受限字段", Kind: "text"},
	)
	config.Types[0].FieldBindings = append(config.Types[0].FieldBindings,
		store.ProjectFieldBinding{FieldID: "public-note"},
		store.ProjectFieldBinding{FieldID: "secret-note", ReadRoleIDs: []string{"qa"}},
	)
	config.Types = append(config.Types,
		store.ProjectWorkItemType{ID: "hidden-parent", Key: "hidden-parent", Name: "初始参与人可见", Visibility: "participants"},
		store.ProjectWorkItemType{ID: "public-parent", Key: "public-parent", Name: "初始项目可见", Visibility: "project"},
		store.ProjectWorkItemType{ID: "privacy-task", Key: "privacy-task", Name: "公开子任务", IsTask: true},
	)
	publish := func(draft store.ProjectDefinition) definitionVersion {
		t.Helper()
		saved, err := saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
		must(t, err)
		release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, saved.Revision)
		must(t, err)
		return release
	}
	v1 := publish(config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "外发事件可见性验证", SpaceID: space.ID}, v1.Revision)
	must(t, err)
	must(t, repo.GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := []string{store.ApplicationScopeEventsRead, store.ApplicationScopeEventsManage}
	app, err := repo.CreateApplication(ctx, admin, store.CreateApplicationInput{Name: "外发验证应用", Visibility: "private", Scopes: scopes})
	must(t, err)
	installed, err := repo.InstallApplication(ctx, admin, store.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	_, err = repo.SetApplicationProjectGrant(ctx, admin, installed.Installation.ID, project.ID, "viewer")
	must(t, err)
	application := issueEventTestPrincipal(t, repo, installed, nil)
	input := store.CreateEventSubscriptionInput{InstallationID: installed.Installation.ID, ProjectID: project.ID,
		EventTypes: []string{"work_item.created", "work_item.updated"}}
	pull, err := repo.CreateEventSubscription(ctx, application, input)
	must(t, err)
	input.EndpointURL = "https://events.example.test/privacy"
	input.SigningSeed = bytes.Repeat([]byte{0x42}, 32)
	webhook, err := repo.CreateEventSubscription(ctx, application, input)
	must(t, err)
	prepared, err := repo.PrepareWebhookVerification(ctx, application, webhook.ID)
	must(t, err)
	_, err = repo.ActivateVerifiedWebhook(ctx, application, prepared)
	must(t, err)
	create := func(typeID, ownerID string) store.Record {
		t.Helper()
		item, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: typeID, Title: typeID, OwnerID: ownerID}, "")
		must(t, err)
		return item
	}
	initiallyPrivate := create("hidden-parent", "")
	initiallyPublic := create("public-parent", "")
	childOfPrivate := create("privacy-task", initiallyPrivate.ID)
	childOfPublic := create("privacy-task", initiallyPublic.ID)
	changed := create("delivery", "")
	secretOnly, err := repo.UpdateRecord(ctx, admin, project.ID, changed.ID, store.UpdateRecordInput{Revision: changed.Revision,
		Values: map[string]json.RawMessage{"secret-note": json.RawMessage(`"first restricted edit"`)}})
	must(t, err)
	title := "同时修改标题、公开字段和受限字段"
	mixed, err := repo.UpdateRecord(ctx, admin, project.ID, changed.ID, store.UpdateRecordInput{Revision: secretOnly.Revision, Title: &title,
		Values: map[string]json.RawMessage{"public-note": json.RawMessage(`"public edit"`), "secret-note": json.RawMessage(`"second restricted edit"`)}})
	must(t, err)

	assertPrivateOutbox := func(item store.Record, eventType string, expectsHiddenField bool) {
		t.Helper()
		var visible, hasSnapshot, hasRawHiddenField bool
		must(t, db.QueryRowContext(ctx, `SELECT customer_visible, customer_payload IS NOT NULL,
			COALESCE(payload #> '{data,fieldIds}' ? 'secret-note', false) FROM event_outbox
			WHERE tenant_id = $1 AND project_id = $2 AND event_type = $3 AND payload #>> '{resource,id}' = $4
			AND (payload #>> '{resource,revision}')::bigint = $5`,
			admin.TenantID, project.ID, eventType, item.ID, item.Revision).Scan(&visible, &hasSnapshot, &hasRawHiddenField))
		if visible || hasSnapshot || hasRawHiddenField != expectsHiddenField {
			t.Fatalf("private event did not preserve internal representation while suppressing public delivery: %s/%s", item.ID, eventType)
		}
	}
	assertPrivateOutbox(initiallyPrivate, "work_item.created", false)
	assertPrivateOutbox(secretOnly, "work_item.updated", true)
	page, err := repo.EventSubscriptionEvents(ctx, application, pull.ID, store.EventFeedQuery{})
	must(t, err)
	if len(page.Items) != 5 || page.HasMore {
		t.Fatalf("unexpected public event list before access changes: %+v", page)
	}
	beforeTail := page.NextCursor
	publicEvents := make(map[string]store.SubscriptionEvent)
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
	if update.Resource.Revision != mixed.Revision || string(update.Data["fieldIds"]) != `["public-note"]` {
		t.Fatalf("public update did not keep only the visible field change: %+v", update)
	}
	_, err = db.ExecContext(ctx, `UPDATE records SET deleted_at=now(),deleted_by_member_id=$4
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, initiallyPublic.ID, admin.MemberID)
	must(t, err)
	deletedPage, err := repo.EventSubscriptionEvents(ctx, application, pull.ID, store.EventFeedQuery{})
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

	claim := func(item store.Record, eventType string) *store.WebhookJob {
		t.Helper()
		job, err := repo.LeaseWebhookDelivery(ctx)
		must(t, err)
		if job == nil || job.SubscriptionID != webhook.ID || job.Event.Resource.ID != item.ID || job.Event.Type != eventType {
			t.Fatalf("webhook did not match the visible, ordered pull event: %s/%s", item.ID, eventType)
		}
		return job
	}
	failed := claim(initiallyPublic, "work_item.created")
	must(t, repo.FinishWebhookDelivery(ctx, *failed, store.WebhookDeliveryResult{StatusCode: 410}))
	for _, item := range []store.Record{childOfPrivate, childOfPublic, changed} {
		job := claim(item, "work_item.created")
		want, err := json.Marshal(publicEvents[item.ID+"work_item.created"])
		must(t, err)
		got, err := json.Marshal(job.Event)
		must(t, err)
		if !bytes.Equal(got, want) {
			t.Fatal("pull and webhook projected different creation metadata")
		}
		must(t, repo.FinishWebhookDelivery(ctx, *job, store.WebhookDeliveryResult{StatusCode: 204}))
	}
	oldLease := claim(mixed, "work_item.updated")
	ready, err := repo.CheckWebhookDelivery(ctx, *oldLease)
	must(t, err)
	if !ready || string(oldLease.Event.Data["fieldIds"]) != `["public-note"]` {
		t.Fatal("pre-change lease did not carry the currently public field")
	}
	suppressedTail := create("public-parent", "")

	config, err = definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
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
	v2 := publish(config)
	appliedV2, err := publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, 1, v2.Revision)
	must(t, err)
	processedTail, err := repo.EventSubscriptionEvents(ctx, application, pull.ID, store.EventFeedQuery{Cursor: beforeTail})
	must(t, err)
	if len(processedTail.Items) != 0 || processedTail.HasMore {
		t.Fatalf("filtered tail generated an event or continuation: %+v", processedTail)
	}
	page, err = repo.EventSubscriptionEvents(ctx, application, pull.ID, store.EventFeedQuery{})
	must(t, err)
	if len(page.Items) != 4 || slices.ContainsFunc(page.Items, func(event store.SubscriptionEvent) bool {
		return event.Resource.ID == initiallyPrivate.ID || event.Resource.ID == initiallyPublic.ID || event.Resource.Revision == secretOnly.Revision && event.Resource.ID == changed.ID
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
	ready, err = repo.CheckWebhookDelivery(ctx, *oldLease)
	must(t, err)
	if ready {
		t.Fatal("a leased payload still exposes metadata after field permissions tightened")
	}
	_, err = repo.ReplayWebhookDelivery(ctx, application, webhook.ID, failed.ID)
	requireDomainError(t, err, http.StatusNotFound, "webhook_delivery_not_found")
	diagnostics, err := repo.WebhookDeliveries(ctx, application, webhook.ID, store.WebhookDeliveryQuery{})
	must(t, err)
	if len(diagnostics.Items) != 4 || slices.ContainsFunc(diagnostics.Items, func(item store.WebhookDelivery) bool { return item.ID == failed.ID }) {
		t.Fatalf("delivery diagnostics included a now-participant-only item: %+v", diagnostics.Items)
	}
	firstDelivery, err := repo.WebhookDeliveries(ctx, application, webhook.ID, store.WebhookDeliveryQuery{Limit: 1})
	must(t, err)
	if len(firstDelivery.Items) != 1 || firstDelivery.NextCursor == "" || firstDelivery.Items[0].ID != diagnostics.Items[0].ID {
		t.Fatalf("delivery history did not return its newest item and continuation: %+v", firstDelivery)
	}
	remainingDeliveries, err := repo.WebhookDeliveries(ctx, application, webhook.ID, store.WebhookDeliveryQuery{Cursor: firstDelivery.NextCursor})
	must(t, err)
	if len(remainingDeliveries.Items) != 3 || remainingDeliveries.NextCursor != "" || remainingDeliveries.Items[0].ID != diagnostics.Items[1].ID {
		t.Fatalf("delivery continuation did not preserve descending order: %+v", remainingDeliveries)
	}
	_, err = db.ExecContext(ctx, `UPDATE event_webhook_deliveries SET lease_expires_at = clock_timestamp() - interval '1 second'
		WHERE tenant_id = $1 AND subscription_id = $2 AND id = $3`, admin.TenantID, webhook.ID, oldLease.ID)
	must(t, err)
	revisedLease := claim(mixed, "work_item.updated")
	ready, err = repo.CheckWebhookDelivery(ctx, *revisedLease)
	must(t, err)
	if !ready || revisedLease.ID != oldLease.ID || revisedLease.Attempt != oldLease.Attempt+1 || string(revisedLease.Event.Data["fieldIds"]) != `[]` {
		t.Fatal("re-leasing did not preserve delivery identity with the newly redacted body")
	}
	must(t, repo.FinishWebhookDelivery(ctx, *revisedLease, store.WebhookDeliveryResult{StatusCode: 204}))
	newPublic := create("hidden-parent", "")
	page, err = repo.EventSubscriptionEvents(ctx, application, pull.ID, store.EventFeedQuery{Cursor: page.NextCursor})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].Resource.ID != newPublic.ID {
		t.Fatalf("new public events did not resume when the type became visible: %+v", page.Items)
	}
	config, err = definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	for i := range config.Types {
		if config.Types[i].ID == "public-parent" {
			config.Types[i].Visibility = "project"
		}
	}
	v3 := publish(config)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, appliedV2.Revision, v3.Revision)
	must(t, err)
	afterTail, err := repo.EventSubscriptionEvents(ctx, application, pull.ID, store.EventFeedQuery{Cursor: processedTail.NextCursor})
	must(t, err)
	if len(afterTail.Items) != 1 || afterTail.HasMore || afterTail.Items[0].Resource.ID != newPublic.ID {
		t.Fatalf("advanced cursor replayed a previously hidden tail or skipped the later event: %+v", afterTail.Items)
	}
	unadvanced, err := repo.EventSubscriptionEvents(ctx, application, pull.ID, store.EventFeedQuery{Cursor: beforeTail})
	must(t, err)
	if len(unadvanced.Items) != 2 || unadvanced.Items[0].Resource.ID != suppressedTail.ID || unadvanced.Items[1].Resource.ID != newPublic.ID {
		t.Fatalf("original cursor should still observe the now-public events above its position: %+v", unadvanced.Items)
	}
}

package store_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func TestCrossSpaceCustomerEventsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.CrossSpaceStoreForTest(db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	source := createLinkTestProject(t, repo, owner, "跨空间订阅来源")
	target := createLinkTestProject(t, repo, owner, "跨空间订阅目标")
	const linkedType = "work_item.cross_space_linked"
	const unlinkedType = "work_item.cross_space_unlinked"
	scopes := []string{store.ApplicationScopeEventsRead, openplatformfixture.ApplicationScopeEventsManage}
	credential := installLinkTestApplication(t, repo, owner, source, "两端事件授权应用", "viewer", scopes)
	lateCredential := installLinkTestApplication(t, repo, owner, source, "事后获授权应用", "viewer", scopes)
	grantTarget := func(installationID string) {
		t.Helper()
		_, err := openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, installationID, target.ID, "viewer")
		must(t, err)
	}
	grantTarget(credential.Installation.ID)
	customer := issueEventTestPrincipal(t, repo, credential, nil)
	late := issueEventTestPrincipal(t, repo, lateCredential, nil)
	subscribe := func(actor store.Principal, projectID, endpoint string) openplatformfixture.EventSubscription {
		t.Helper()
		input := openplatformfixture.CreateEventSubscriptionInput{
			InstallationID: actor.InstallationID,
			ProjectID:      projectID,
			EventTypes:     []string{linkedType, unlinkedType},
			EndpointURL:    endpoint,
		}
		if endpoint != "" {
			input.SigningSeed = bytes.Repeat([]byte{34}, 32)
		}
		subscription, err := openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(actor), input)
		must(t, err)
		if endpoint != "" {
			prepared, err := openPlatformTestService(repo).PrepareWebhookVerification(ctx, openPlatformEventActor(actor), subscription.ID)
			must(t, err)
			_, err = openPlatformTestService(repo).ActivateVerifiedWebhook(ctx, openPlatformEventActor(actor), prepared)
			must(t, err)
		}
		return subscription
	}
	sourceFeed := subscribe(customer, source.ID, "")
	targetFeed := subscribe(customer, target.ID, "")
	lateFeed := subscribe(late, source.ID, "")
	webhook := subscribe(customer, source.ID, "https://events.example.test/cross-space")

	makeRelation := func(name, sourceType, targetType string) store.CrossSpaceRelation {
		t.Helper()
		r, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(owner), source.SpaceID, store.CreateCrossSpaceRelationInput{
			Name: name, ReverseName: name + "（反向）",
			Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: sourceType},
			Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: targetType},
		})
		must(t, err)
		active, err := crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(owner), target.SpaceID, r.ID, r.Revision)
		must(t, err)
		return active
	}
	makeRecord := func(projectID, kind, title string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, owner, projectID, store.CreateRecordInput{TypeID: kind, Title: title}, "")
		must(t, err)
		return record
	}
	connect := func(relationID, anchorID, peerID string) store.CrossSpaceRecordLink {
		t.Helper()
		link, err := crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(owner), source.ID, anchorID, store.CreateCrossSpaceRecordLinkInput{
			RelationID: relationID, TargetProjectID: target.ID, TargetRecordID: peerID,
		})
		must(t, err)
		return link
	}
	anchor := makeRecord(source.ID, "bug", "来源保留的工作项标题")
	peer := makeRecord(target.ID, "bug", "对端保留的工作项标题")
	relation := makeRelation("客户订阅关联", "bug", "bug")
	privateSource := makeRecord(source.ID, "private-case", "保密来源")
	privateTarget := makeRecord(target.ID, "private-case", "保密对端")
	secretAtSource := connect(makeRelation("来源受限", "private-case", "bug").ID, privateSource.ID, peer.ID)
	secretAtTarget := connect(makeRelation("目标受限", "bug", "private-case").ID, anchor.ID, privateTarget.ID)
	first := connect(relation.ID, anchor.ID, peer.ID)
	if retry := connect(relation.ID, anchor.ID, peer.ID); retry.ID != first.ID {
		t.Fatalf("duplicate link changed its resource identity: %+v", retry)
	}
	must(t, crossSpace.DeleteCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(owner), target.ID, peer.ID, first.ID))
	second := connect(relation.ID, anchor.ID, peer.ID)
	for _, project := range []store.Project{source, target} {
		_, err := definitionServiceForTest(repo).DeleteProject(ctx, definitionActorForTest(owner), project.ID, 1)
		requireDomainError(t, err, http.StatusConflict, "project_has_cross_space_relations")
	}

	pull := func(actor store.Principal, subscriptionID string, count int) []eventkit.SubscriptionEvent {
		t.Helper()
		page, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(actor), subscriptionID, openplatformfixture.EventFeedQuery{})
		must(t, err)
		if len(page.Items) != count || page.HasMore || page.NextCursor == "" {
			t.Fatalf("want %d visible events for %s: %+v", count, subscriptionID, page)
		}
		return page.Items
	}
	sourceEvents := pull(customer, sourceFeed.ID, 3)
	targetEvents := pull(customer, targetFeed.ID, 3)
	// The source subscription stays active while its peer project is recycled.
	// Reproject only after both projects have returned to active scope.
	_, err := db.ExecContext(ctx, `UPDATE projects SET deleted_at = statement_timestamp(),
		deleted_by_member_id = $3, lifecycle_revision = 2 WHERE (tenant_id, id) = ($1, $2)`,
		owner.TenantID, target.ID, owner.MemberID)
	must(t, err)
	pull(customer, sourceFeed.ID, 0)
	_, err = openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(customer), targetFeed.ID, openplatformfixture.EventFeedQuery{})
	requireDomainError(t, err, http.StatusNotFound, "event_subscription_not_found")
	_, err = db.ExecContext(ctx, `UPDATE projects SET deleted_at = NULL, deleted_by_member_id = NULL, lifecycle_revision = 3
		WHERE (tenant_id, id) = ($1, $2)`, owner.TenantID, target.ID)
	must(t, err)
	pull(customer, sourceFeed.ID, 3)
	pull(customer, targetFeed.ID, 3)

	auditor := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, auditor.MemberID))
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), source.ID, auditor.MemberID, "admin")
	must(t, err)
	pull(auditor, sourceFeed.ID, 0)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), target.ID, auditor.MemberID, "viewer")
	must(t, err)
	pull(auditor, sourceFeed.ID, 3)
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(owner), target.ID, auditor.MemberID))
	pull(auditor, sourceFeed.ID, 0)
	for index, want := range []struct {
		kind string
		link store.CrossSpaceRecordLink
	}{{linkedType, first}, {unlinkedType, first}, {linkedType, second}} {
		assertCrossSpaceCustomerEvent(t, sourceEvents[index], source.ID, want.kind, want.link)
		assertCrossSpaceCustomerEvent(t, targetEvents[index], target.ID, want.kind, want.link)
		if sourceEvents[index].ID == targetEvents[index].ID {
			t.Fatal("two project-scoped outbox entries share an event ID")
		}
	}
	for _, link := range []store.CrossSpaceRecordLink{secretAtSource, secretAtTarget} {
		var internal, public int
		must(t, db.QueryRowContext(ctx, `SELECT count(*), count(customer_payload)
			FROM event_outbox WHERE tenant_id = $1 AND payload #>> '{resource,id}' = $2`, owner.TenantID, link.ID).Scan(&internal, &public))
		if internal != 2 || public != 0 {
			t.Fatalf("private cross-space endpoints escaped the emit-time projection: internal=%d public=%d", internal, public)
		}
	}

	// Losing visibility of either endpoint suppresses both sides, despite keeping both grants.
	_, err = setWorkItemArchived(repo, ctx, owner, source.ID, anchor.ID, lifecycleFixtureRevision(t, repo, owner, source.ID, anchor.ID), true)
	must(t, err)
	pull(customer, sourceFeed.ID, 0)
	pull(customer, targetFeed.ID, 0)
	_, err = setWorkItemArchived(repo, ctx, owner, source.ID, anchor.ID, lifecycleFixtureRevision(t, repo, owner, source.ID, anchor.ID), false)
	must(t, err)
	_, err = setWorkItemArchived(repo, ctx, owner, target.ID, peer.ID, lifecycleFixtureRevision(t, repo, owner, target.ID, peer.ID), true)
	must(t, err)
	pull(customer, sourceFeed.ID, 0)
	pull(customer, targetFeed.ID, 0)
	_, err = setWorkItemArchived(repo, ctx, owner, target.ID, peer.ID, lifecycleFixtureRevision(t, repo, owner, target.ID, peer.ID), false)
	must(t, err)
	setVisibility := func(project store.Project, bugVisibility string) {
		t.Helper()
		draft, err := definitionFixtureDraft(ctx, repo, owner, project.SpaceID)
		must(t, err)
		for index := range draft.Types {
			switch draft.Types[index].ID {
			case "bug":
				draft.Types[index].Visibility = bugVisibility
			case "private-case":
				draft.Types[index].Visibility = "project"
			}
		}
		release := publishDefinitionFixture(t, repo, owner, project.SpaceID, draft)
		current, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), project.ID)
		must(t, err)
		_, err = publishDefinitionFixtureToProject(ctx, repo, owner, project.ID, current.Revision, release.Revision)
		must(t, err)
	}
	for _, project := range []store.Project{source, target} {
		setVisibility(project, "participants")
		pull(customer, sourceFeed.ID, 0)
		pull(customer, targetFeed.ID, 0)
		setVisibility(project, "project")
	}
	// Making formerly private endpoints public cannot recover their missing emit-time snapshots.
	pull(customer, sourceFeed.ID, 3)
	pull(customer, targetFeed.ID, 3)

	grantTarget(lateCredential.Installation.ID)
	pull(late, lateFeed.ID, 0)
	_, err = db.ExecContext(ctx, `UPDATE event_outbox SET occurred_at = $3 WHERE tenant_id = $1 AND event_id = $2`,
		owner.TenantID, sourceEvents[0].ID, time.Now().UTC().AddDate(0, 0, -8))
	must(t, err)
	_, err = openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(customer), sourceFeed.ID, openplatformfixture.EventFeedQuery{})
	requireDomainError(t, err, http.StatusGone, "event_cursor_expired")
	pull(late, lateFeed.ID, 0)
	pull(auditor, sourceFeed.ID, 0)
	_, err = db.ExecContext(ctx, `UPDATE event_outbox SET occurred_at = $3 WHERE tenant_id = $1 AND event_id = $2`,
		owner.TenantID, sourceEvents[0].ID, sourceEvents[0].OccurredAt)
	must(t, err)

	lease := func(event eventkit.SubscriptionEvent) openplatformfixture.WebhookJob {
		t.Helper()
		job, err := openPlatformTestService(repo).LeaseWebhookDelivery(ctx)
		must(t, err)
		if job == nil || job.Event.ID != event.ID || job.SubscriptionID != webhook.ID {
			t.Fatalf("expected webhook to lease project event %s: %+v", event.ID, job)
		}
		body, err := json.Marshal(event)
		must(t, err)
		queuedBody, err := json.Marshal(job.Event)
		must(t, err)
		if !bytes.Equal(body, queuedBody) {
			t.Fatal("pull and webhook returned different payloads")
		}
		return *job
	}
	failed := lease(sourceEvents[0])
	must(t, openPlatformTestService(repo).FinishWebhookDelivery(ctx, failed, openplatformfixture.WebhookDeliveryResult{StatusCode: http.StatusGone}))
	inFlight := lease(sourceEvents[1])
	valid, err := openPlatformTestService(repo).CheckWebhookDelivery(ctx, inFlight)
	must(t, err)
	if !valid {
		t.Fatal("an authorized webhook lease failed pre-send checking")
	}
	setWorkerSpaceRecycled(t, ctx, db, owner, target.SpaceID, true)
	pull(customer, sourceFeed.ID, 0)
	_, err = openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(customer), targetFeed.ID, openplatformfixture.EventFeedQuery{})
	requireDomainError(t, err, http.StatusNotFound, "event_subscription_not_found")
	valid, err = openPlatformTestService(repo).CheckWebhookDelivery(ctx, inFlight)
	must(t, err)
	if valid {
		t.Fatal("cross-space webhook passed pre-send checking with a recycled counterpart space")
	}
	must(t, openPlatformTestService(repo).FinishWebhookDelivery(ctx, inFlight, openplatformfixture.WebhookDeliveryResult{StatusCode: http.StatusNoContent}))
	parked, err := openPlatformTestService(repo).LeaseWebhookDelivery(ctx)
	must(t, err)
	if parked != nil {
		t.Fatalf("recycled counterpart space yielded outbound work: %+v", parked)
	}
	setWorkerSpaceRecycled(t, ctx, db, owner, target.SpaceID, false)
	pull(customer, sourceFeed.ID, 3)
	// Member without counterpart project membership cannot list or replay cross-space webhook deliveries.
	auditorDeliveries, err := openPlatformTestService(repo).WebhookDeliveries(ctx, openPlatformEventActor(auditor), webhook.ID, openplatformfixture.WebhookDeliveryQuery{})
	must(t, err)
	if len(auditorDeliveries.Items) != 0 {
		t.Fatalf("member without counterpart membership saw cross-space deliveries: %+v", auditorDeliveries)
	}
	_, err = openPlatformTestService(repo).ReplayWebhookDelivery(ctx, openPlatformEventActor(auditor), webhook.ID, failed.ID)
	requireDomainError(t, err, http.StatusNotFound, "webhook_delivery_not_found")
	valid, err = openPlatformTestService(repo).CheckWebhookDelivery(ctx, inFlight)
	must(t, err)
	if !valid {
		t.Fatal("restoring the counterpart space did not resume the retained webhook lease")
	}

	assertRevoked := func() {
		t.Helper()
		pull(customer, sourceFeed.ID, 0)
		valid, err := openPlatformTestService(repo).CheckWebhookDelivery(ctx, inFlight)
		must(t, err)
		if valid {
			t.Fatal("webhook passed pre-send checks with a stale counterpart grant")
		}
		_, err = openPlatformTestService(repo).ReplayWebhookDelivery(ctx, openPlatformEventActor(customer), webhook.ID, failed.ID)
		requireDomainError(t, err, http.StatusNotFound, "webhook_delivery_not_found")
		history, err := openPlatformTestService(repo).WebhookDeliveries(ctx, openPlatformEventActor(customer), webhook.ID, openplatformfixture.WebhookDeliveryQuery{})
		must(t, err)
		if len(history.Items) != 0 {
			t.Fatalf("delivery history exposed cross-space event IDs after revocation: %+v", history)
		}
	}
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, credential.Installation.ID, target.ID))
	assertRevoked()
	_, err = openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(customer), targetFeed.ID, openplatformfixture.EventFeedQuery{})
	requireDomainError(t, err, http.StatusGone, "event_subscription_revoked")
	grantTarget(credential.Installation.ID)
	assertRevoked()
	must(t, openPlatformTestService(repo).FinishWebhookDelivery(ctx, inFlight, openplatformfixture.WebhookDeliveryResult{StatusCode: http.StatusNoContent}))
	oldPending, err := openPlatformTestService(repo).LeaseWebhookDelivery(ctx)
	must(t, err)
	if oldPending != nil {
		t.Fatalf("counterpart re-grant revived a pending webhook: %+v", oldPending)
	}
	for _, eventID := range []string{inFlight.Event.ID, sourceEvents[2].ID} {
		var status string
		must(t, db.QueryRowContext(ctx, `SELECT status FROM event_webhook_deliveries
			WHERE tenant_id = $1 AND subscription_id = $2 AND event_id = $3`, owner.TenantID, webhook.ID, eventID).Scan(&status))
		if status != "canceled" {
			t.Fatalf("stale delivery was not canceled: %s", status)
		}
	}

	fresh := connect(relation.ID, makeRecord(source.ID, "bug", "新授权来源").ID, peer.ID)
	freshEvent := pull(customer, sourceFeed.ID, 1)[0]
	assertCrossSpaceCustomerEvent(t, freshEvent, source.ID, linkedType, fresh)
	if latest := pull(late, lateFeed.ID, 1)[0]; latest.ID != freshEvent.ID {
		t.Fatalf("subsequent authorization did not allow a newly emitted event: %+v", latest)
	}
	revokeLease := lease(freshEvent)
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(owner), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	pull(customer, sourceFeed.ID, 0)
	valid, err = openPlatformTestService(repo).CheckWebhookDelivery(ctx, revokeLease)
	must(t, err)
	if valid {
		t.Fatal("revoked relationship remained authorized for webhook delivery")
	}

	t.Run("delivery retains endpoint IDs after outbox pruning", func(t *testing.T) {
		ctx := t.Context()
		readDelivery := func() [3]string {
			t.Helper()
			var value [3]string
			must(t, db.QueryRowContext(ctx, `SELECT payload #>> '{data,sourceRecordId}',
				payload #>> '{data,targetRecordId}', xmin::text FROM event_webhook_deliveries
				WHERE (tenant_id,subscription_id,id)=($1,$2,$3)`, owner.TenantID, webhook.ID, revokeLease.ID).
				Scan(&value[0], &value[1], &value[2]))
			return value
		}
		before := readDelivery()
		if before[0] != fresh.SourceRecordID || before[1] != fresh.TargetRecordID {
			t.Fatalf("delivery stored different endpoint IDs: %+v", before)
		}
		_, err := db.ExecContext(ctx, `DELETE FROM event_outbox WHERE (tenant_id,event_id)=($1,$2)`, owner.TenantID, freshEvent.ID)
		must(t, err)
		if after := readDelivery(); after != before {
			t.Fatalf("outbox retention changed the stored delivery: %+v", after)
		}
	})
}

func assertCrossSpaceCustomerEvent(t *testing.T, event eventkit.SubscriptionEvent, projectID, eventType string, link store.CrossSpaceRecordLink) {
	t.Helper()
	if event.ID == "" || event.ProjectID != projectID || event.Type != eventType || event.SchemaVersion != 1 ||
		event.Resource.Type != "cross_space_link" || event.Resource.ID != link.ID || event.Resource.Revision != 0 ||
		event.Actor == nil || event.Actor.Kind != "member" || event.Actor.ApplicationID != "" || event.Actor.InstallationID != "" {
		t.Fatalf("unexpected cross-space event envelope: %+v", event)
	}
	expected := map[string]string{
		"relationId": link.RelationID, "sourceProjectId": link.SourceProjectID, "sourceRecordId": link.SourceRecordID,
		"targetProjectId": link.TargetProjectID, "targetRecordId": link.TargetRecordID,
	}
	if len(event.Data) != len(expected) {
		t.Fatalf("cross-space event exposed a noncontract data field: %+v", event.Data)
	}
	for key, want := range expected {
		var actual string
		if err := json.Unmarshal(event.Data[key], &actual); err != nil || actual != want {
			t.Fatalf("event field %s: got %q, want %q, err=%v", key, actual, want, err)
		}
	}
}

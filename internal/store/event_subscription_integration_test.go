package store_test

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/identityfixture"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

type eventTestInstallation struct {
	owner      store.Principal
	app        store.Principal
	credential openplatformfixture.ApplicationInstallationCredential
	project    store.Project
}

func exerciseEventSubscriptions(t *testing.T, db *sql.DB, repo *store.Store, owner store.Principal) {
	t.Helper()
	ctx := t.Context()
	otherOwner := otherTenantAdmin(t, db)
	otherOwner.RequestID = "foreign-event-tenant"
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, otherOwner.TenantID, otherOwner.MemberID))
	scopes := []string{"events:read", "events:manage"}
	definition, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.CreateApplicationInput{Name: "应用订阅验证", Visibility: "shared", Scopes: scopes})
	must(t, err)
	first := installEventTestApplication(t, repo, owner, definition.ID, scopes, "第一租户事件项目")
	second := installEventTestApplication(t, repo, otherOwner, definition.ID, scopes, "第二租户事件项目")
	projectOnlyAdmin := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), first.project.ID, projectOnlyAdmin.MemberID, "admin")
	must(t, err)
	readOnlyApp := issueEventTestPrincipal(t, repo, first.credential, []string{"events:read"})
	manageOnlyApp := issueEventTestPrincipal(t, repo, first.credential, []string{"events:manage"})

	input := openplatformfixture.CreateEventSubscriptionInput{InstallationID: first.credential.Installation.ID, ProjectID: first.project.ID,
		EventTypes: []string{"work_item.created", "work_item.updated"}}
	_, err = openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(projectOnlyAdmin), input)
	requireStatus(t, err, http.StatusForbidden)
	tenantOnly, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(owner), owner.RequestID, identityfixture.CreateTenantMemberInput{
		Kind: identityfixture.MemberKindAgent, Name: "Tenant-only event administrator",
	})
	must(t, err)
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, tenantOnly.ID))
	tenantOnlyAdmin := store.Principal{TenantID: owner.TenantID, MemberID: tenantOnly.ID}
	_, err = openPlatformTestService(repo).EventSubscriptions(ctx, openPlatformEventActor(tenantOnlyAdmin), first.project.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(tenantOnlyAdmin), input)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(readOnlyApp), input)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = openPlatformTestService(repo).EventSubscriptions(ctx, openPlatformEventActor(readOnlyApp), first.project.ID)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(second.app), input)
	requireStatus(t, err, http.StatusNotFound)
	manageDefinition, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.CreateApplicationInput{
		Name: "没有事件读取批准的应用", Visibility: "private", Scopes: scopes,
	})
	must(t, err)
	manageInstallation, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.InstallApplicationInput{
		ApplicationID: manageDefinition.ID, Scopes: []string{openplatformfixture.ApplicationScopeEventsManage},
	})
	must(t, err)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, manageInstallation.Installation.ID, first.project.ID, "viewer")
	must(t, err)
	unapproved := input
	unapproved.InstallationID = manageInstallation.Installation.ID
	_, err = openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(owner), unapproved)
	requireDomainError(t, err, http.StatusConflict, "event_subscription_grant_required")
	private := input
	private.EventTypes = []string{"project.member_added"}
	_, err = openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(owner), private)
	requireStatus(t, err, http.StatusBadRequest)
	subscription, err := openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(first.app), input)
	must(t, err)
	if subscription.ID == "" || subscription.StartCursor == "" {
		t.Fatalf("pull subscription is missing its identity or enrollment cursor: %+v", subscription)
	}
	_, err = openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(manageOnlyApp), subscription.ID, openplatformfixture.EventFeedQuery{})
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = openPlatformTestService(repo).EventSubscriptionCheckpoint(ctx, openPlatformEventActor(manageOnlyApp), subscription.ID)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(tenantOnlyAdmin), subscription.ID, openplatformfixture.EventFeedQuery{})
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	mixed := first.app
	mixed.MemberID = owner.MemberID
	_, err = openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(mixed), subscription.ID, openplatformfixture.EventFeedQuery{})
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	_, err = openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(second.app), subscription.ID, openplatformfixture.EventFeedQuery{})
	requireStatus(t, err, http.StatusNotFound)
	initial, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(readOnlyApp), subscription.ID, openplatformfixture.EventFeedQuery{})
	must(t, err)
	if len(initial.Items) != 0 || initial.HasMore || initial.NextCursor == "" {
		t.Fatalf("new subscription replayed events before registration: %+v", initial)
	}

	otherInput := input
	otherInput.InstallationID = second.credential.Installation.ID
	otherInput.ProjectID = second.project.ID
	otherSubscription, err := openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(otherOwner), otherInput)
	must(t, err)
	_, err = openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(second.app), otherSubscription.ID, openplatformfixture.EventFeedQuery{Cursor: initial.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	tampered, err := base64.RawURLEncoding.DecodeString(initial.NextCursor)
	must(t, err)
	tampered[len(tampered)-1] ^= 1
	_, err = openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(readOnlyApp), subscription.ID,
		openplatformfixture.EventFeedQuery{Cursor: base64.RawURLEncoding.EncodeToString(tampered)})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	created := createEventTestRecord(t, repo, first, "private-subscription-title")
	foreign := createEventTestRecord(t, repo, second, "foreign-subscription-tenant-title")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), first.project.ID, "chen", "viewer")
	must(t, err)
	changedTitle := "private-subscription-update-title"
	_, err = updateRecordForTest(repo, ctx, owner, first.project.ID, created.ID, store.UpdateRecordInput{Revision: created.Revision, Title: &changedTitle,
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"private-subscription-update-evidence"`)}})
	must(t, err)
	pull, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(readOnlyApp), subscription.ID, openplatformfixture.EventFeedQuery{Cursor: initial.NextCursor, Limit: 1})
	must(t, err)
	if len(pull.Items) != 1 || !pull.HasMore || pull.NextCursor == initial.NextCursor {
		t.Fatalf("first event page has wrong size, progress or continuation: %+v", pull)
	}
	assertSubscriptionWorkItem(t, pull.Items[0], first, "work_item.created", created.ID)
	continued, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(readOnlyApp), subscription.ID, openplatformfixture.EventFeedQuery{Cursor: pull.NextCursor, Limit: 1})
	must(t, err)
	if len(continued.Items) != 1 || continued.HasMore || continued.NextCursor == pull.NextCursor {
		t.Fatalf("event continuation did not traverse the filtered stream: %+v", continued)
	}
	assertSubscriptionWorkItem(t, continued.Items[0], first, "work_item.updated", created.ID)
	secondPage, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(second.app), otherSubscription.ID, openplatformfixture.EventFeedQuery{})
	must(t, err)
	if len(secondPage.Items) != 1 || secondPage.HasMore {
		t.Fatalf("other installation saw events outside its scoped stream: %+v", secondPage)
	}
	assertSubscriptionWorkItem(t, secondPage.Items[0], second, "work_item.created", foreign.ID)

	expired := createEventTestRecord(t, repo, first, "即将超过补拉保留期")
	_, err = db.ExecContext(ctx, `UPDATE event_outbox SET occurred_at = clock_timestamp() - interval '8 days'
	  WHERE tenant_id = $1 AND project_id = $2 AND event_type = 'work_item.created' AND payload->'resource'->>'id' = $3`,
		owner.TenantID, first.project.ID, expired.ID)
	must(t, err)
	_, err = openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(readOnlyApp), subscription.ID, openplatformfixture.EventFeedQuery{Cursor: continued.NextCursor})
	requireDomainError(t, err, http.StatusGone, "event_cursor_expired")
	checkpoint, err := openPlatformTestService(repo).EventSubscriptionCheckpoint(ctx, openPlatformEventActor(readOnlyApp), subscription.ID)
	must(t, err)
	empty, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(readOnlyApp), subscription.ID, openplatformfixture.EventFeedQuery{Cursor: checkpoint.Cursor})
	must(t, err)
	if checkpoint.Cursor == "" || len(empty.Items) != 0 {
		t.Fatalf("checkpoint returned expired events or no restart cursor: %+v", empty)
	}
	fresh := createEventTestRecord(t, repo, first, "补拉恢复后的新增事件")
	afterCheckpoint, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(readOnlyApp), subscription.ID, openplatformfixture.EventFeedQuery{Cursor: checkpoint.Cursor})
	must(t, err)
	if len(afterCheckpoint.Items) != 1 {
		t.Fatalf("checkpoint did not resume from its scoped watermark: %+v", afterCheckpoint)
	}
	assertSubscriptionWorkItem(t, afterCheckpoint.Items[0], first, "work_item.created", fresh.ID)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, first.credential.Installation.ID, first.project.ID, "editor")
	must(t, err)
	_, err = openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(readOnlyApp), subscription.ID, openplatformfixture.EventFeedQuery{Cursor: afterCheckpoint.NextCursor})
	must(t, err)

	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, first.credential.Installation.ID, first.project.ID))
	_, err = openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(readOnlyApp), subscription.ID, openplatformfixture.EventFeedQuery{})
	requireDomainError(t, err, http.StatusGone, "event_subscription_revoked")
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, first.credential.Installation.ID, first.project.ID, "viewer")
	must(t, err)
	_, err = openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(readOnlyApp), subscription.ID, openplatformfixture.EventFeedQuery{Cursor: afterCheckpoint.NextCursor})
	requireDomainError(t, err, http.StatusGone, "event_subscription_revoked")
	replacement, err := openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(first.app), input)
	must(t, err)
	newEnrollment, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(readOnlyApp), replacement.ID, openplatformfixture.EventFeedQuery{})
	must(t, err)
	if replacement.ID == subscription.ID || len(newEnrollment.Items) != 0 {
		t.Fatalf("new authorization epoch revived old subscription or replayed its history: %+v", newEnrollment)
	}
	must(t, openPlatformTestService(repo).UninstallApplication(ctx, openPlatformSubject(owner), owner.RequestID, first.credential.Installation.ID))
	_, err = openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(first.app), replacement.ID, openplatformfixture.EventFeedQuery{})
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	_, err = openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(owner), replacement.ID, openplatformfixture.EventFeedQuery{})
	requireDomainError(t, err, http.StatusGone, "event_subscription_revoked")
	_, err = openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(second.app), otherSubscription.ID, openplatformfixture.EventFeedQuery{Cursor: secondPage.NextCursor})
	must(t, err)
}

func assertSubscriptionWorkItem(t *testing.T, item eventkit.SubscriptionEvent, installation eventTestInstallation, eventType, recordID string) {
	t.Helper()
	encoded, err := json.Marshal(item)
	must(t, err)
	if item.ID == "" || item.Type != eventType || item.TenantID != installation.owner.TenantID ||
		item.ProjectID != installation.project.ID || item.Resource.ID != recordID || strings.Contains(string(encoded), "private-subscription") ||
		bytes.Contains(encoded, []byte(`"memberId"`)) {
		t.Fatalf("invalid or private event projection: %s", encoded)
	}
	if _, leaked := item.Data["assigneeIds"]; leaked {
		t.Fatalf("subscription projection exposed work item assignees: %s", encoded)
	}
}

func exerciseWebhookDelivery(t *testing.T, db *sql.DB, repo *store.Store, owner store.Principal) {
	t.Helper()
	ctx := t.Context()
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	scopes := []string{"events:read", "events:manage"}
	definition, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.CreateApplicationInput{Name: "Webhook 验证应用", Visibility: "private", Scopes: scopes})
	must(t, err)
	installation := installEventTestApplication(t, repo, owner, definition.ID, scopes, "Webhook 投递项目")
	const endpoint = "https://events.example.test/ones"
	seed := bytes.Repeat([]byte{0x8f}, 32)
	subscription, err := openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(installation.app), openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: installation.credential.Installation.ID, ProjectID: installation.project.ID,
		EventTypes: []string{"work_item.created"}, EndpointURL: endpoint, SigningSeed: seed,
	})
	must(t, err)
	if subscription.StartCursor != "" {
		t.Fatalf("pending webhook already exposed an active enrollment cursor: %+v", subscription)
	}
	createEventTestRecord(t, repo, installation, "Webhook 验证之前的记录")
	_, err = openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(installation.app), subscription.ID, openplatformfixture.EventFeedQuery{})
	requireDomainError(t, err, http.StatusConflict, "event_subscription_pending")
	job, err := openPlatformTestService(repo).LeaseWebhookDelivery(ctx)
	must(t, err)
	if job != nil {
		t.Fatal("pending webhook became eligible for delivery")
	}
	prepared, err := openPlatformTestService(repo).PrepareWebhookVerification(ctx, openPlatformEventActor(installation.app), subscription.ID)
	must(t, err)
	changed := prepared
	changed.EndpointURL = endpoint + "/changed"
	_, err = openPlatformTestService(repo).ActivateVerifiedWebhook(ctx, openPlatformEventActor(installation.app), changed)
	requireDomainError(t, err, http.StatusConflict, "webhook_verification_changed")
	activated, err := openPlatformTestService(repo).ActivateVerifiedWebhook(ctx, openPlatformEventActor(installation.app), prepared)
	must(t, err)
	if activated.ID != subscription.ID || activated.StartCursor == "" {
		t.Fatalf("verified webhook did not start a new enrollment watermark: %+v", activated)
	}
	job, err = openPlatformTestService(repo).LeaseWebhookDelivery(ctx)
	must(t, err)
	if job != nil {
		t.Fatal("activation queued a pre-verification event")
	}

	created := createEventTestRecord(t, repo, installation, "private-subscription-webhook-title")
	type leaseResult struct {
		job *openplatformfixture.WebhookJob
		err error
	}
	results := make(chan leaseResult, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			job, err := openPlatformTestService(repo).LeaseWebhookDelivery(ctx)
			results <- leaseResult{job, err}
		}()
	}
	close(start)
	for range 2 {
		result := <-results
		must(t, result.err)
		if result.job != nil {
			if job != nil {
				t.Fatal("concurrent workers leased the same outbox event twice")
			}
			job = result.job
		}
	}
	if job == nil || job.ID == "" || job.LeaseToken == "" || job.Attempt != 1 || job.EndpointURL != endpoint ||
		job.SubscriptionID != subscription.ID || job.TenantID != owner.TenantID || !bytes.Equal(job.SigningSeed, seed) {
		t.Fatal("leased job omitted scoped delivery details")
	}
	assertSubscriptionWorkItem(t, job.Event, installation, "work_item.created", created.ID)
	ready, err := openPlatformTestService(repo).CheckWebhookDelivery(ctx, *job)
	must(t, err)
	if !ready {
		t.Fatal("first lease could not pass the final authorization check")
	}
	list := func() openplatformfixture.WebhookDelivery {
		t.Helper()
		page, err := openPlatformTestService(repo).WebhookDeliveries(ctx, openPlatformEventActor(installation.app), subscription.ID, openplatformfixture.WebhookDeliveryQuery{Limit: 20})
		must(t, err)
		if len(page.Items) != 1 || page.Items[0].ID != job.ID || page.Items[0].EventID != job.Event.ID {
			t.Fatalf("expected a single durable queue row for the event, got %+v", page)
		}
		return page.Items[0]
	}
	if item := list(); item.Status != "leased" || item.AttemptCount != 1 {
		t.Fatalf("first job did not persist its lease: %+v", item)
	}
	rejectInvalidState := func(setClause, constraint string) {
		t.Helper()
		_, err := db.ExecContext(ctx, `UPDATE event_webhook_deliveries SET `+setClause+`
			WHERE (tenant_id, subscription_id, id) = ($1, $2, $3)`, owner.TenantID, subscription.ID, job.ID)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != constraint {
			t.Fatalf("wanted Webhook constraint %s, got %v", constraint, err)
		}
	}
	rejectInvalidState(`last_attempt_at = NULL`, "webhook_delivery_attempt_metadata")
	rejectInvalidState(`deadline_at = NULL`, "webhook_delivery_cycle_deadline")
	_, err = openPlatformTestService(repo).ReplayWebhookDelivery(ctx, openPlatformEventActor(installation.app), subscription.ID, job.ID)
	requireDomainError(t, err, http.StatusConflict, "webhook_delivery_not_replayable")
	must(t, openPlatformTestService(repo).FinishWebhookDelivery(ctx, *job, openplatformfixture.WebhookDeliveryResult{StatusCode: 503, RetryAfter: 30 * time.Second}))
	if item := list(); item.Status != "retrying" || item.AttemptCount != 1 || item.LastStatusCode != 503 || item.NextAttemptAt == nil {
		t.Fatalf("retryable response did not persist retry state: %+v", item)
	}
	rejectInvalidState(`deadline_at = NULL, cycle_attempts = 0`, "webhook_delivery_status_cycle")
	tooSoon, err := openPlatformTestService(repo).LeaseWebhookDelivery(ctx)
	must(t, err)
	if tooSoon != nil {
		t.Fatal("retry occurred before its persisted due time")
	}
	_, err = db.ExecContext(ctx, `UPDATE event_webhook_deliveries SET next_attempt_at = clock_timestamp() - interval '1 second'
	  WHERE tenant_id = $1 AND subscription_id = $2 AND id = $3`, owner.TenantID, subscription.ID, job.ID)
	must(t, err)
	retry, err := openPlatformTestService(repo).LeaseWebhookDelivery(ctx)
	must(t, err)
	if retry == nil || retry.ID != job.ID || retry.Event.ID != job.Event.ID || retry.LeaseToken == job.LeaseToken || retry.Attempt != 2 {
		t.Fatal("retry did not keep stable event and delivery IDs under a new lease")
	}
	must(t, openPlatformTestService(repo).FinishWebhookDelivery(ctx, *job, openplatformfixture.WebhookDeliveryResult{StatusCode: 204}))
	if item := list(); item.Status != "leased" || item.AttemptCount != 2 {
		t.Fatalf("stale success acknowledgment changed a subsequent lease: %+v", item)
	}
	must(t, openPlatformTestService(repo).FinishWebhookDelivery(ctx, *retry, openplatformfixture.WebhookDeliveryResult{StatusCode: 410}))
	if item := list(); item.Status != "failed" || item.LastStatusCode != 410 || item.AttemptCount != 2 || item.FinishedAt == nil {
		t.Fatalf("terminal HTTP response did not end the delivery: %+v", item)
	}
	_, err = db.ExecContext(ctx, `UPDATE event_webhook_deliveries SET finished_at = clock_timestamp() - interval '8 days'
	  WHERE tenant_id = $1 AND subscription_id = $2 AND id = $3`, owner.TenantID, subscription.ID, job.ID)
	must(t, err)
	_, err = openPlatformTestService(repo).ReplayWebhookDelivery(ctx, openPlatformEventActor(installation.app), subscription.ID, job.ID)
	requireDomainError(t, err, http.StatusConflict, "webhook_delivery_not_replayable")
	_, err = db.ExecContext(ctx, `UPDATE event_webhook_deliveries SET finished_at = clock_timestamp()
	  WHERE tenant_id = $1 AND subscription_id = $2 AND id = $3`, owner.TenantID, subscription.ID, job.ID)
	must(t, err)
	readOnly := issueEventTestPrincipal(t, repo, installation.credential, []string{store.ApplicationScopeEventsRead})
	_, err = openPlatformTestService(repo).ReplayWebhookDelivery(ctx, openPlatformEventActor(readOnly), subscription.ID, job.ID)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = openPlatformTestService(repo).WebhookDeliveries(ctx, openPlatformEventActor(readOnly), subscription.ID, openplatformfixture.WebhookDeliveryQuery{})
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	replayed, err := openPlatformTestService(repo).ReplayWebhookDelivery(ctx, openPlatformEventActor(installation.app), subscription.ID, job.ID)
	must(t, err)
	if replayed.Status != "pending" || replayed.ID != job.ID || replayed.EventID != job.Event.ID ||
		replayed.AttemptCount != 2 || replayed.LastAttemptAt == nil {
		t.Fatalf("manual replay did not reuse the failed delivery identity: %+v", replayed)
	}
	rejectInvalidState(`deadline_at = clock_timestamp(), cycle_attempts = 1`, "webhook_delivery_status_cycle")
	manual, err := openPlatformTestService(repo).LeaseWebhookDelivery(ctx)
	must(t, err)
	if manual == nil || manual.ID != job.ID || manual.Attempt != 3 {
		t.Fatal("manual replay did not preserve the total attempt counter")
	}
	must(t, openPlatformTestService(repo).FinishWebhookDelivery(ctx, *manual, openplatformfixture.WebhookDeliveryResult{StatusCode: 204}))
	if item := list(); item.Status != "delivered" || item.LastStatusCode != 204 || item.AttemptCount != 3 || item.FinishedAt == nil {
		t.Fatalf("successful response did not acknowledge the resumed delivery: %+v", item)
	}
	_, err = openPlatformTestService(repo).ReplayWebhookDelivery(ctx, openPlatformEventActor(installation.app), subscription.ID, job.ID)
	requireDomainError(t, err, http.StatusConflict, "webhook_delivery_not_replayable")
	completed, err := openPlatformTestService(repo).LeaseWebhookDelivery(ctx)
	must(t, err)
	if completed != nil {
		t.Fatal("acknowledged job was automatically redelivered")
	}

	last := createEventTestRecord(t, repo, installation, "Webhook 授权撤销之前领取的记录")
	createEventTestRecord(t, repo, installation, "Webhook 授权撤销之前尚未领取的记录")
	pending, err := openPlatformTestService(repo).LeaseWebhookDelivery(ctx)
	must(t, err)
	if pending == nil || pending.ID == job.ID {
		t.Fatal("new event did not receive its own durable delivery identity")
	}
	assertSubscriptionWorkItem(t, pending.Event, installation, "work_item.created", last.ID)
	_, err = db.ExecContext(ctx, `UPDATE event_webhook_deliveries SET lease_expires_at = clock_timestamp() - interval '1 second'
	  WHERE tenant_id = $1 AND subscription_id = $2 AND id = $3`, owner.TenantID, subscription.ID, pending.ID)
	must(t, err)
	resumed, err := openPlatformTestService(repo).LeaseWebhookDelivery(ctx)
	must(t, err)
	if resumed == nil || resumed.ID != pending.ID || resumed.Attempt != 2 || resumed.LeaseToken == pending.LeaseToken {
		t.Fatal("new worker could not recover the expired lease without a new delivery identity")
	}
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, installation.credential.Installation.ID, installation.project.ID))
	ready, err = openPlatformTestService(repo).CheckWebhookDelivery(ctx, *resumed)
	must(t, err)
	if ready {
		t.Fatal("revoked grant still passed the pre-send check on an already leased job")
	}
	must(t, openPlatformTestService(repo).FinishWebhookDelivery(ctx, *resumed, openplatformfixture.WebhookDeliveryResult{StatusCode: 204}))
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, installation.credential.Installation.ID, installation.project.ID, "viewer")
	must(t, err)
	afterRevocation, err := openPlatformTestService(repo).LeaseWebhookDelivery(ctx)
	must(t, err)
	if afterRevocation != nil {
		t.Fatal("new grant epoch revived an old webhook delivery")
	}
	var state string
	must(t, db.QueryRowContext(ctx, `SELECT status FROM event_webhook_deliveries WHERE tenant_id = $1 AND subscription_id = $2 AND id = $3`,
		owner.TenantID, subscription.ID, pending.ID).Scan(&state))
	if state != "canceled" {
		t.Fatalf("unusable leased delivery did not end in canceled state: %s", state)
	}
	_, err = openPlatformTestService(repo).WebhookDeliveries(ctx, openPlatformEventActor(installation.app), subscription.ID, openplatformfixture.WebhookDeliveryQuery{})
	requireDomainError(t, err, http.StatusGone, "event_subscription_revoked")
	diagnostics, err := openPlatformTestService(repo).WebhookDeliveries(ctx, openPlatformEventActor(owner), subscription.ID, openplatformfixture.WebhookDeliveryQuery{})
	must(t, err)
	if len(diagnostics.Items) != 3 || diagnostics.Items[0].Status != "canceled" || diagnostics.Items[0].AttemptCount != 0 ||
		diagnostics.Items[0].LastAttemptAt != nil || diagnostics.Items[1].ID != pending.ID ||
		diagnostics.Items[1].Status != "canceled" || diagnostics.Items[1].AttemptCount != 2 {
		t.Fatalf("authorized administrator could not inspect revoked delivery history: %+v", diagnostics)
	}
}

func installEventTestApplication(t *testing.T, repo *store.Store, owner store.Principal, applicationID string,
	scopes []string, projectName string) eventTestInstallation {
	t.Helper()
	ctx := t.Context()
	project, _ := createApplicationNodeProject(t, repo, owner, projectName)
	credential, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: applicationID, Scopes: scopes})
	must(t, err)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, credential.Installation.ID, project.ID, "viewer")
	must(t, err)
	return eventTestInstallation{owner: owner, app: issueEventTestPrincipal(t, repo, credential, nil), credential: credential, project: project}
}

func issueEventTestPrincipal(t *testing.T, repo *store.Store, credential openplatformfixture.ApplicationInstallationCredential, scopes []string) store.Principal {
	t.Helper()
	ctx := t.Context()
	token, err := openPlatformTestService(repo).IssueApplicationToken(ctx, credential.ClientID, credential.ClientSecret, scopes)
	must(t, err)
	actor, err := resolveOpenPlatformTestPrincipal(ctx, repo, token.AccessToken)
	must(t, err)
	actor.RequestID = "event-subscription-integration"
	return actor
}

func createEventTestRecord(t *testing.T, repo *store.Store, installation eventTestInstallation, title string) store.Record {
	t.Helper()
	record, err := createRecordForTest(repo, t.Context(), installation.owner, installation.project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: title, Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"private-subscription-evidence"`)},
		AssigneeIDs: []string{installation.owner.MemberID},
	}, "")
	must(t, err)
	return record
}

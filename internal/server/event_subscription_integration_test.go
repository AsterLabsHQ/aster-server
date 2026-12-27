package server_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

type eventTestInstallation struct {
	owner      testworld.Actor
	app        testworld.Actor
	credential openplatformbiz.ApplicationInstallationCredential
	project    definitionmodel.Project
}

func TestEventSubscriptionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	otherOwner := otherTenantAdmin(t, db)
	otherOwner.RequestID = "foreign-event-tenant"
	must(t, world.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	must(t, world.BootstrapTenantAdmin(ctx, otherOwner.TenantID, otherOwner.MemberID))
	scopes := []string{"events:read", "events:manage"}
	definition, err := world.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, owner), owner.RequestID, openplatformbiz.CreateApplicationInput{Name: "应用订阅验证", Visibility: "shared", Scopes: scopes})
	must(t, err)
	first := installEventTestApplication(t, world, owner, definition.ID, scopes, "第一租户事件项目")
	second := installEventTestApplication(t, world, otherOwner, definition.ID, scopes, "第二租户事件项目")
	projectOnlyAdmin := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), first.project.ID, projectOnlyAdmin.MemberID, "admin")
	must(t, err)
	readOnlyApp := issueEventTestPrincipal(t, world, first.credential, []string{"events:read"})
	manageOnlyApp := issueEventTestPrincipal(t, world, first.credential, []string{"events:manage"})

	input := openplatformbiz.CreateEventSubscriptionInput{InstallationID: first.credential.Installation.ID, ProjectID: first.project.ID,
		EventTypes: []string{"work_item.created", "work_item.updated"}}
	_, err = world.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, projectOnlyAdmin), input)
	requireStatus(t, err, http.StatusForbidden)
	tenantOnly, err := world.Identity.CreateTenantMember(ctx, identityTestSubject(t, owner), owner.RequestID, identitybiz.CreateTenantMemberInput{
		Kind: identity.MemberKindAgent, Name: "Tenant-only event administrator",
	})
	must(t, err)
	must(t, world.BootstrapTenantAdmin(ctx, owner.TenantID, tenantOnly.ID))
	tenantOnlyAdmin := testworld.Actor{TenantID: owner.TenantID, MemberID: tenantOnly.ID}
	_, err = world.OpenPlatform.EventSubscriptions(ctx, testSubscriptionActor(t, tenantOnlyAdmin), first.project.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = world.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, tenantOnlyAdmin), input)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = world.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, readOnlyApp), input)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = world.OpenPlatform.EventSubscriptions(ctx, testSubscriptionActor(t, readOnlyApp), first.project.ID)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = world.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, second.app), input)
	requireStatus(t, err, http.StatusNotFound)
	manageDefinition, err := world.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, owner), owner.RequestID, openplatformbiz.CreateApplicationInput{
		Name: "没有事件读取批准的应用", Visibility: "private", Scopes: scopes,
	})
	must(t, err)
	manageInstallation, err := world.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, owner), owner.RequestID, openplatformbiz.InstallApplicationInput{
		ApplicationID: manageDefinition.ID, Scopes: []string{openplatformbiz.ApplicationScopeEventsManage},
	})
	must(t, err)
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, owner), owner.RequestID, manageInstallation.Installation.ID, first.project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	unapproved := input
	unapproved.InstallationID = manageInstallation.Installation.ID
	_, err = world.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, owner), unapproved)
	requireDomainError(t, err, http.StatusConflict, "event_subscription_grant_required")
	private := input
	private.EventTypes = []string{"project.member_added"}
	_, err = world.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, owner), private)
	requireStatus(t, err, http.StatusBadRequest)
	subscription, err := world.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, first.app), input)
	must(t, err)
	if subscription.ID == "" || subscription.StartCursor == "" {
		t.Fatalf("pull subscription is missing its identity or enrollment cursor: %+v", subscription)
	}
	_, err = world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, manageOnlyApp), subscription.ID, openplatformbiz.EventFeedQuery{})
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = world.OpenPlatform.EventSubscriptionCheckpoint(ctx, testSubscriptionActor(t, manageOnlyApp), subscription.ID)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, tenantOnlyAdmin), subscription.ID, openplatformbiz.EventFeedQuery{})
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = world.OpenPlatform.EventSubscriptionEvents(ctx, openplatformbiz.EventActor{Bearer: testBearer(first.app)}, subscription.ID, openplatformbiz.EventFeedQuery{})
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	_, err = world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, second.app), subscription.ID, openplatformbiz.EventFeedQuery{})
	requireStatus(t, err, http.StatusNotFound)
	initial, err := world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, readOnlyApp), subscription.ID, openplatformbiz.EventFeedQuery{})
	must(t, err)
	if len(initial.Items) != 0 || initial.HasMore || initial.NextCursor == "" {
		t.Fatalf("new subscription replayed events before registration: %+v", initial)
	}

	otherInput := input
	otherInput.InstallationID = second.credential.Installation.ID
	otherInput.ProjectID = second.project.ID
	otherSubscription, err := world.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, otherOwner), otherInput)
	must(t, err)
	_, err = world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, second.app), otherSubscription.ID, openplatformbiz.EventFeedQuery{Cursor: initial.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	tampered, err := base64.RawURLEncoding.DecodeString(initial.NextCursor)
	must(t, err)
	tampered[len(tampered)-1] ^= 1
	_, err = world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, readOnlyApp), subscription.ID,
		openplatformbiz.EventFeedQuery{Cursor: base64.RawURLEncoding.EncodeToString(tampered)})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	created := createEventTestRecord(t, world, first, "private-subscription-title")
	foreign := createEventTestRecord(t, world, second, "foreign-subscription-tenant-title")
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), first.project.ID, "chen", "viewer")
	must(t, err)
	changedTitle := "private-subscription-update-title"
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, owner, first.project.ID, created.ID, workitemtx.UpdateRecordTxInput{Revision: created.Revision, Title: &changedTitle,
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"private-subscription-update-evidence"`)}})
	must(t, err)
	pull, err := world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, readOnlyApp), subscription.ID, openplatformbiz.EventFeedQuery{Cursor: initial.NextCursor, Limit: 1})
	must(t, err)
	if len(pull.Items) != 1 || !pull.HasMore || pull.NextCursor == initial.NextCursor {
		t.Fatalf("first event page has wrong size, progress or continuation: %+v", pull)
	}
	assertSubscriptionWorkItem(t, pull.Items[0], first, "work_item.created", created.ID)
	continued, err := world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, readOnlyApp), subscription.ID, openplatformbiz.EventFeedQuery{Cursor: pull.NextCursor, Limit: 1})
	must(t, err)
	if len(continued.Items) != 1 || continued.HasMore || continued.NextCursor == pull.NextCursor {
		t.Fatalf("event continuation did not traverse the filtered stream: %+v", continued)
	}
	assertSubscriptionWorkItem(t, continued.Items[0], first, "work_item.updated", created.ID)
	secondPage, err := world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, second.app), otherSubscription.ID, openplatformbiz.EventFeedQuery{})
	must(t, err)
	if len(secondPage.Items) != 1 || secondPage.HasMore {
		t.Fatalf("other installation saw events outside its scoped stream: %+v", secondPage)
	}
	assertSubscriptionWorkItem(t, secondPage.Items[0], second, "work_item.created", foreign.ID)

	expired := createEventTestRecord(t, world, first, "即将超过补拉保留期")
	_, err = db.ExecContext(ctx, `UPDATE event_outbox SET occurred_at = clock_timestamp() - interval '8 days'
	  WHERE tenant_id = $1 AND project_id = $2 AND event_type = 'work_item.created' AND payload->'resource'->>'id' = $3`,
		owner.TenantID, first.project.ID, expired.ID)
	must(t, err)
	_, err = world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, readOnlyApp), subscription.ID, openplatformbiz.EventFeedQuery{Cursor: continued.NextCursor})
	requireDomainError(t, err, http.StatusGone, "event_cursor_expired")
	checkpoint, err := world.OpenPlatform.EventSubscriptionCheckpoint(ctx, testSubscriptionActor(t, readOnlyApp), subscription.ID)
	must(t, err)
	empty, err := world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, readOnlyApp), subscription.ID, openplatformbiz.EventFeedQuery{Cursor: checkpoint.Cursor})
	must(t, err)
	if checkpoint.Cursor == "" || len(empty.Items) != 0 {
		t.Fatalf("checkpoint returned expired events or no restart cursor: %+v", empty)
	}
	fresh := createEventTestRecord(t, world, first, "补拉恢复后的新增事件")
	afterCheckpoint, err := world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, readOnlyApp), subscription.ID, openplatformbiz.EventFeedQuery{Cursor: checkpoint.Cursor})
	must(t, err)
	if len(afterCheckpoint.Items) != 1 {
		t.Fatalf("checkpoint did not resume from its scoped watermark: %+v", afterCheckpoint)
	}
	assertSubscriptionWorkItem(t, afterCheckpoint.Items[0], first, "work_item.created", fresh.ID)
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, owner), owner.RequestID, first.credential.Installation.ID, first.project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	_, err = world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, readOnlyApp), subscription.ID, openplatformbiz.EventFeedQuery{Cursor: afterCheckpoint.NextCursor})
	must(t, err)

	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, owner), owner.RequestID, first.credential.Installation.ID, first.project.ID))
	_, err = world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, readOnlyApp), subscription.ID, openplatformbiz.EventFeedQuery{})
	requireDomainError(t, err, http.StatusGone, "event_subscription_revoked")
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, owner), owner.RequestID, first.credential.Installation.ID, first.project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	_, err = world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, readOnlyApp), subscription.ID, openplatformbiz.EventFeedQuery{Cursor: afterCheckpoint.NextCursor})
	requireDomainError(t, err, http.StatusGone, "event_subscription_revoked")
	replacement, err := world.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, first.app), input)
	must(t, err)
	newEnrollment, err := world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, readOnlyApp), replacement.ID, openplatformbiz.EventFeedQuery{})
	must(t, err)
	if replacement.ID == subscription.ID || len(newEnrollment.Items) != 0 {
		t.Fatalf("new authorization epoch revived old subscription or replayed its history: %+v", newEnrollment)
	}
	must(t, world.OpenPlatform.UninstallApplication(ctx, identityTestSubject(t, owner), owner.RequestID, first.credential.Installation.ID))
	_, err = world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, first.app), replacement.ID, openplatformbiz.EventFeedQuery{})
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	_, err = world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, owner), replacement.ID, openplatformbiz.EventFeedQuery{})
	requireDomainError(t, err, http.StatusGone, "event_subscription_revoked")
	_, err = world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, second.app), otherSubscription.ID, openplatformbiz.EventFeedQuery{Cursor: secondPage.NextCursor})
	must(t, err)
}

func assertSubscriptionWorkItem(t *testing.T, item eventmodel.SubscriptionEvent, installation eventTestInstallation, eventType, recordID string) {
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

func TestWebhookDeliveryLeasesAndRevocationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	must(t, world.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	scopes := []string{"events:read", "events:manage"}
	definition, err := world.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, owner), owner.RequestID, openplatformbiz.CreateApplicationInput{Name: "Webhook 验证应用", Visibility: "private", Scopes: scopes})
	must(t, err)
	installation := installEventTestApplication(t, world, owner, definition.ID, scopes, "Webhook 投递项目")
	const endpoint = "https://events.example.test/ones"
	seed := bytes.Repeat([]byte{0x8f}, 32)
	subscription, err := world.OpenPlatform.CreateEventSubscription(ctx, testSubscriptionActor(t, installation.app), openplatformbiz.CreateEventSubscriptionInput{
		InstallationID: installation.credential.Installation.ID, ProjectID: installation.project.ID,
		EventTypes: []string{"work_item.created"}, EndpointURL: endpoint, SigningSeed: seed,
	})
	must(t, err)
	if subscription.StartCursor != "" {
		t.Fatalf("pending webhook already exposed an active enrollment cursor: %+v", subscription)
	}
	createEventTestRecord(t, world, installation, "Webhook 验证之前的记录")
	_, err = world.OpenPlatform.EventSubscriptionEvents(ctx, testSubscriptionActor(t, installation.app), subscription.ID, openplatformbiz.EventFeedQuery{})
	requireDomainError(t, err, http.StatusConflict, "event_subscription_pending")
	job, err := world.OpenPlatform.LeaseWebhookDelivery(ctx)
	must(t, err)
	if job != nil {
		t.Fatal("pending webhook became eligible for delivery")
	}
	prepared, err := world.OpenPlatform.PrepareWebhookVerification(ctx, testSubscriptionActor(t, installation.app), subscription.ID)
	must(t, err)
	changed := prepared
	changed.EndpointURL = endpoint + "/changed"
	_, err = world.OpenPlatform.ActivateVerifiedWebhook(ctx, testSubscriptionActor(t, installation.app), changed)
	requireDomainError(t, err, http.StatusConflict, "webhook_verification_changed")
	activated, err := world.OpenPlatform.ActivateVerifiedWebhook(ctx, testSubscriptionActor(t, installation.app), prepared)
	must(t, err)
	if activated.ID != subscription.ID || activated.StartCursor == "" {
		t.Fatalf("verified webhook did not start a new enrollment watermark: %+v", activated)
	}
	job, err = world.OpenPlatform.LeaseWebhookDelivery(ctx)
	must(t, err)
	if job != nil {
		t.Fatal("activation queued a pre-verification event")
	}

	created := createEventTestRecord(t, world, installation, "private-subscription-webhook-title")
	type leaseResult struct {
		job *openplatform.WebhookJob
		err error
	}
	results := make(chan leaseResult, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			job, err := world.OpenPlatform.LeaseWebhookDelivery(ctx)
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
	ready, err := world.OpenPlatform.CheckWebhookDelivery(ctx, *job)
	must(t, err)
	if !ready {
		t.Fatal("first lease could not pass the final authorization check")
	}
	list := func() openplatformbiz.WebhookDelivery {
		t.Helper()
		page, err := world.OpenPlatform.WebhookDeliveries(ctx, testSubscriptionActor(t, installation.app), subscription.ID, openplatformbiz.WebhookDeliveryQuery{Limit: 20})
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
	_, err = world.OpenPlatform.ReplayWebhookDelivery(ctx, testSubscriptionActor(t, installation.app), subscription.ID, job.ID)
	requireDomainError(t, err, http.StatusConflict, "webhook_delivery_not_replayable")
	must(t, world.OpenPlatform.FinishWebhookDelivery(ctx, *job, webhook.DeliveryResult{StatusCode: 503, RetryAfter: 30 * time.Second}))
	if item := list(); item.Status != "retrying" || item.AttemptCount != 1 || item.LastStatusCode != 503 || item.NextAttemptAt == nil {
		t.Fatalf("retryable response did not persist retry state: %+v", item)
	}
	rejectInvalidState(`deadline_at = NULL, cycle_attempts = 0`, "webhook_delivery_status_cycle")
	tooSoon, err := world.OpenPlatform.LeaseWebhookDelivery(ctx)
	must(t, err)
	if tooSoon != nil {
		t.Fatal("retry occurred before its persisted due time")
	}
	_, err = db.ExecContext(ctx, `UPDATE event_webhook_deliveries SET next_attempt_at = clock_timestamp() - interval '1 second'
	  WHERE tenant_id = $1 AND subscription_id = $2 AND id = $3`, owner.TenantID, subscription.ID, job.ID)
	must(t, err)
	retry, err := world.OpenPlatform.LeaseWebhookDelivery(ctx)
	must(t, err)
	if retry == nil || retry.ID != job.ID || retry.Event.ID != job.Event.ID || retry.LeaseToken == job.LeaseToken || retry.Attempt != 2 {
		t.Fatal("retry did not keep stable event and delivery IDs under a new lease")
	}
	must(t, world.OpenPlatform.FinishWebhookDelivery(ctx, *job, webhook.DeliveryResult{StatusCode: 204}))
	if item := list(); item.Status != "leased" || item.AttemptCount != 2 {
		t.Fatalf("stale success acknowledgment changed a subsequent lease: %+v", item)
	}
	must(t, world.OpenPlatform.FinishWebhookDelivery(ctx, *retry, webhook.DeliveryResult{StatusCode: 410}))
	if item := list(); item.Status != "failed" || item.LastStatusCode != 410 || item.AttemptCount != 2 || item.FinishedAt == nil {
		t.Fatalf("terminal HTTP response did not end the delivery: %+v", item)
	}
	_, err = db.ExecContext(ctx, `UPDATE event_webhook_deliveries SET finished_at = clock_timestamp() - interval '8 days'
	  WHERE tenant_id = $1 AND subscription_id = $2 AND id = $3`, owner.TenantID, subscription.ID, job.ID)
	must(t, err)
	_, err = world.OpenPlatform.ReplayWebhookDelivery(ctx, testSubscriptionActor(t, installation.app), subscription.ID, job.ID)
	requireDomainError(t, err, http.StatusConflict, "webhook_delivery_not_replayable")
	_, err = db.ExecContext(ctx, `UPDATE event_webhook_deliveries SET finished_at = clock_timestamp()
	  WHERE tenant_id = $1 AND subscription_id = $2 AND id = $3`, owner.TenantID, subscription.ID, job.ID)
	must(t, err)
	readOnly := issueEventTestPrincipal(t, world, installation.credential, []string{openplatformbiz.ApplicationScopeEventsRead})
	_, err = world.OpenPlatform.ReplayWebhookDelivery(ctx, testSubscriptionActor(t, readOnly), subscription.ID, job.ID)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = world.OpenPlatform.WebhookDeliveries(ctx, testSubscriptionActor(t, readOnly), subscription.ID, openplatformbiz.WebhookDeliveryQuery{})
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	replayed, err := world.OpenPlatform.ReplayWebhookDelivery(ctx, testSubscriptionActor(t, installation.app), subscription.ID, job.ID)
	must(t, err)
	if replayed.Status != "pending" || replayed.ID != job.ID || replayed.EventID != job.Event.ID ||
		replayed.AttemptCount != 2 || replayed.LastAttemptAt == nil {
		t.Fatalf("manual replay did not reuse the failed delivery identity: %+v", replayed)
	}
	rejectInvalidState(`deadline_at = clock_timestamp(), cycle_attempts = 1`, "webhook_delivery_status_cycle")
	manual, err := world.OpenPlatform.LeaseWebhookDelivery(ctx)
	must(t, err)
	if manual == nil || manual.ID != job.ID || manual.Attempt != 3 {
		t.Fatal("manual replay did not preserve the total attempt counter")
	}
	must(t, world.OpenPlatform.FinishWebhookDelivery(ctx, *manual, webhook.DeliveryResult{StatusCode: 204}))
	if item := list(); item.Status != "delivered" || item.LastStatusCode != 204 || item.AttemptCount != 3 || item.FinishedAt == nil {
		t.Fatalf("successful response did not acknowledge the resumed delivery: %+v", item)
	}
	_, err = world.OpenPlatform.ReplayWebhookDelivery(ctx, testSubscriptionActor(t, installation.app), subscription.ID, job.ID)
	requireDomainError(t, err, http.StatusConflict, "webhook_delivery_not_replayable")
	completed, err := world.OpenPlatform.LeaseWebhookDelivery(ctx)
	must(t, err)
	if completed != nil {
		t.Fatal("acknowledged job was automatically redelivered")
	}

	last := createEventTestRecord(t, world, installation, "Webhook 授权撤销之前领取的记录")
	createEventTestRecord(t, world, installation, "Webhook 授权撤销之前尚未领取的记录")
	pending, err := world.OpenPlatform.LeaseWebhookDelivery(ctx)
	must(t, err)
	if pending == nil || pending.ID == job.ID {
		t.Fatal("new event did not receive its own durable delivery identity")
	}
	assertSubscriptionWorkItem(t, pending.Event, installation, "work_item.created", last.ID)
	_, err = db.ExecContext(ctx, `UPDATE event_webhook_deliveries SET lease_expires_at = clock_timestamp() - interval '1 second'
	  WHERE tenant_id = $1 AND subscription_id = $2 AND id = $3`, owner.TenantID, subscription.ID, pending.ID)
	must(t, err)
	resumed, err := world.OpenPlatform.LeaseWebhookDelivery(ctx)
	must(t, err)
	if resumed == nil || resumed.ID != pending.ID || resumed.Attempt != 2 || resumed.LeaseToken == pending.LeaseToken {
		t.Fatal("new worker could not recover the expired lease without a new delivery identity")
	}
	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, owner), owner.RequestID, installation.credential.Installation.ID, installation.project.ID))
	ready, err = world.OpenPlatform.CheckWebhookDelivery(ctx, *resumed)
	must(t, err)
	if ready {
		t.Fatal("revoked grant still passed the pre-send check on an already leased job")
	}
	must(t, world.OpenPlatform.FinishWebhookDelivery(ctx, *resumed, webhook.DeliveryResult{StatusCode: 204}))
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, owner), owner.RequestID, installation.credential.Installation.ID, installation.project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	afterRevocation, err := world.OpenPlatform.LeaseWebhookDelivery(ctx)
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
	_, err = world.OpenPlatform.WebhookDeliveries(ctx, testSubscriptionActor(t, installation.app), subscription.ID, openplatformbiz.WebhookDeliveryQuery{})
	requireDomainError(t, err, http.StatusGone, "event_subscription_revoked")
	diagnostics, err := world.OpenPlatform.WebhookDeliveries(ctx, testSubscriptionActor(t, owner), subscription.ID, openplatformbiz.WebhookDeliveryQuery{})
	must(t, err)
	if len(diagnostics.Items) != 3 || diagnostics.Items[0].Status != "canceled" || diagnostics.Items[0].AttemptCount != 0 ||
		diagnostics.Items[0].LastAttemptAt != nil || diagnostics.Items[1].ID != pending.ID ||
		diagnostics.Items[1].Status != "canceled" || diagnostics.Items[1].AttemptCount != 2 {
		t.Fatalf("authorized administrator could not inspect revoked delivery history: %+v", diagnostics)
	}
}

func installEventTestApplication(t *testing.T, world *projectfixture.World, owner testworld.Actor, applicationID string,
	scopes []string, projectName string) eventTestInstallation {
	t.Helper()
	ctx := t.Context()
	project, _ := createApplicationNodeProject(t, world, owner, projectName)
	credential, err := world.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, owner), owner.RequestID, openplatformbiz.InstallApplicationInput{ApplicationID: applicationID, Scopes: scopes})
	must(t, err)
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, owner), owner.RequestID, credential.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	return eventTestInstallation{owner: owner, app: issueEventTestPrincipal(t, world, credential, nil), credential: credential, project: project}
}

func issueEventTestPrincipal(t *testing.T, world *projectfixture.World, credential openplatformbiz.ApplicationInstallationCredential, scopes []string) testworld.Actor {
	t.Helper()
	ctx := t.Context()
	token, err := world.OpenPlatform.IssueApplicationToken(ctx, credential.Installation.TenantID, credential.ClientID, credential.ClientSecret, scopes)
	must(t, err)
	actor, err := resolveApplicationTestActor(ctx, world.OpenPlatform, token.AccessToken)
	must(t, err)
	actor.RequestID = "event-subscription-integration"
	return actor
}

func createEventTestRecord(t *testing.T, world *projectfixture.World, installation eventTestInstallation, title string) workitemmodel.Record {
	t.Helper()
	record, err := createAPITestRecord(t, world.WorkItems, t.Context(), installation.owner, installation.project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: title, Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"private-subscription-evidence"`)},
		AssigneeIDs: []string{installation.owner.MemberID},
	}, "")
	must(t, err)
	return record
}

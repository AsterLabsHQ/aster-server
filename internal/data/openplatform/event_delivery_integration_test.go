package openplatform_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	webhookbiz "github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

const publishedConfigEvent = "project.config_published"

type eventTestFixture struct {
	ctx          context.Context
	db           *sql.DB
	service      *openplatform.Service
	owner        authz.Subject
	reader       openplatformbiz.EventActor
	bearer       authz.InstallationBearer
	installation string
	project      string
}

func newEventTestFixture(t *testing.T) eventTestFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	conn := pgfixture.Open(t, ctx)
	return newEventTenantTestFixture(t, ctx, conn, "events-tenant", "events-project")
}

func newEventTenantTestFixture(t *testing.T, ctx context.Context, conn *sql.DB, tenant, project string) eventTestFixture {
	t.Helper()
	service := openplatform.NewService(platformdb.NewTxManager(conn))
	seedOpenPlatformTenant(t, ctx, conn, tenant)
	owner := seedOpenPlatformMember(t, ctx, conn, tenant, "owner", true)
	seedOpenPlatformProject(t, ctx, conn, owner, project)
	execOpenPlatform(t, ctx, conn, `INSERT INTO project_config_revisions (tenant_id,project_id,revision,snapshot,definition)
		VALUES ($1,$2,1,'{}','{}')`, tenant, project)
	scopes := []string{"events:read", "events:manage"}
	app, err := service.CreateApplication(ctx, owner, "create-events-app", openplatformbiz.CreateApplicationInput{Name: "Event fixtures", Scopes: scopes})
	mustOpenPlatform(t, err)
	credential, err := service.InstallApplication(ctx, owner, "install-events-app",
		openplatformbiz.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	mustOpenPlatform(t, err)
	id := credential.Installation.ID
	_, err = service.PutApplicationProjectGrant(ctx, owner, "grant-events-project", id, project, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	mustOpenPlatform(t, err)
	token, err := service.IssueApplicationToken(ctx, credential.Installation.TenantID, credential.ClientID, credential.ClientSecret, nil)
	mustOpenPlatform(t, err)
	bearer, err := service.ResolveApplicationToken(ctx, token.AccessToken)
	mustOpenPlatform(t, err)
	return eventTestFixture{ctx: ctx, db: conn, service: service, owner: owner, reader: openplatformbiz.EventActor{Subject: bearer.Subject(), Bearer: bearer},
		bearer: bearer, installation: id, project: project}
}

func (f eventTestFixture) publish(t *testing.T, eventID string, visible bool, occurredAt any) {
	t.Helper()
	mustOpenPlatform(t, platformdb.NewTxManager(f.db).ReadWrite(f.ctx, func(tx *sql.Tx) error {
		return f.stageEvent(tx, eventID, visible, occurredAt)
	}))
}

func (f eventTestFixture) stageEvent(tx *sql.Tx, eventID string, visible bool, occurredAt any) error {
	event, err := json.Marshal(map[string]any{
		"event_id": eventID, "tenant_id": f.owner.TenantID(), "project_id": f.project, "type": publishedConfigEvent,
		"schema_version": 1, "occurred_at": occurredAt, "resource": map[string]any{"type": "project_config", "id": f.project, "revision": 1},
		"data": map[string]int{"revision": 1},
	})
	if err != nil {
		return err
	}
	if err := outbox.AppendProjectAuditAndOutboxTx(f.ctx, tx, outbox.ProjectAuditAndOutboxEntry{
		EventID: eventID, TenantID: f.owner.TenantID(), ProjectID: f.project, ActorMemberID: f.owner.MemberID(),
		RequestID: eventID, EventType: publishedConfigEvent, SchemaVersion: 1, ResourceType: "project_config",
		ResourceID: f.project, ResourceRevision: 1, Details: []byte(`{}`), Payload: event, CustomerPayload: event,
		OccurredAt: time.Now().UTC(),
	}); err != nil {
		return err
	}
	if visible {
		return nil
	}
	// Preserve a valid customer snapshot to verify that visibility is checked independently.
	_, err = tx.ExecContext(f.ctx, `UPDATE event_outbox SET customer_visible = false WHERE event_id = $1`, eventID)
	return err
}

func (f eventTestFixture) subscribe(t *testing.T, endpoint string) openplatformbiz.EventSubscription {
	t.Helper()
	input := openplatformbiz.CreateEventSubscriptionInput{InstallationID: f.installation, ProjectID: f.project,
		EventTypes: []string{publishedConfigEvent}, EndpointURL: endpoint}
	if endpoint != "" {
		input.SigningSeed = bytes.Repeat([]byte{7}, 32)
	}
	result, err := f.service.CreateEventSubscription(f.ctx, f.reader, input)
	mustOpenPlatform(t, err)
	if endpoint != "" {
		prepared, err := f.service.PrepareWebhookVerification(f.ctx, f.reader, result.ID)
		mustOpenPlatform(t, err)
		result, err = f.service.ActivateVerifiedWebhook(f.ctx, f.reader, prepared)
		mustOpenPlatform(t, err)
	}
	return result
}

func TestEventFeedScopeAndGrantEpochOnPostgres(t *testing.T) {
	f := newEventTestFixture(t)
	pull := f.subscribe(t, "")
	checkpoint, err := f.service.EventSubscriptionCheckpoint(f.ctx, f.reader, pull.ID)
	mustOpenPlatform(t, err)
	read := func(actor openplatformbiz.EventActor, cursor string) (openplatformbiz.EventFeedPage, error) {
		return f.service.EventSubscriptionEvents(f.ctx, actor, pull.ID, openplatformbiz.EventFeedQuery{Limit: 1, Cursor: cursor})
	}

	f.publish(t, "visible-config", true, time.Now().UTC())
	actual, err := read(f.reader, checkpoint.Cursor)
	mustOpenPlatform(t, err)
	if len(actual.Items) != 1 || actual.Items[0].ID != "visible-config" || actual.HasMore || actual.NextCursor == "" {
		t.Fatalf("unexpected public feed: %+v", actual)
	}
	f.publish(t, "suppressed-config", false, time.Now().UTC())
	afterHidden, err := read(f.reader, checkpoint.Cursor)
	mustOpenPlatform(t, err)
	if !reflect.DeepEqual(actual.Items, afterHidden.Items) || actual.HasMore != afterHidden.HasMore {
		t.Fatal("hidden event affected the visible feed or its pagination")
	}
	_, err = read(openplatformbiz.EventActor{Subject: f.owner}, actual.NextCursor)
	requireOpenPlatformError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = read(openplatformbiz.EventActor{Subject: f.bearer.Subject()}, checkpoint.Cursor)
	requireOpenPlatformError(t, err, http.StatusUnauthorized, "invalid_token")

	mustOpenPlatform(t, f.service.RemoveApplicationProjectGrant(f.ctx, f.owner, "revoke-events", f.installation, f.project))
	_, err = f.service.PutApplicationProjectGrant(f.ctx, f.owner, "regrant-events", f.installation, f.project, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	mustOpenPlatform(t, err)
	_, err = read(f.reader, actual.NextCursor)
	requireOpenPlatformError(t, err, http.StatusGone, "event_subscription_revoked")
}

func TestEventSubscriptionAndWebhookFollowProjectCommitOrderOnPostgres(t *testing.T) {
	f := newEventTestFixture(t)
	const endpoint = "https://events.example.test/hooks"
	const lowRaw = "written-first-committed-second"
	const highRaw = "written-second-committed-first"
	f.publish(t, "before-enrollment", true, time.Now().UTC())
	pull := f.subscribe(t, "")
	hook := f.subscribe(t, endpoint)
	read := func(subscription openplatformbiz.EventSubscription, cursor string, wantID string) string {
		t.Helper()
		page, err := f.service.EventSubscriptionEvents(f.ctx, f.reader, subscription.ID, openplatformbiz.EventFeedQuery{Limit: 1, Cursor: cursor})
		mustOpenPlatform(t, err)
		if page.HasMore || page.NextCursor == "" || (wantID == "" && len(page.Items) != 0) ||
			(wantID != "" && (len(page.Items) != 1 || page.Items[0].ID != wantID)) {
			t.Fatalf("poll of %s = %+v, want only %q", subscription.ID, page, wantID)
		}
		return page.NextCursor
	}
	f.publish(t, "before-split-commit", true, time.Now().UTC())
	beforeSplit := read(pull, pull.StartCursor, "before-split-commit")
	checkpoint, err := f.service.EventSubscriptionCheckpoint(f.ctx, f.reader, pull.ID)
	mustOpenPlatform(t, err)
	mustOpenPlatform(t, f.service.EnqueueWebhookDeliveries(f.ctx))

	firstCtx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	staged := make(chan struct{})
	commit := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- platformdb.NewTxManager(f.db).ReadWrite(firstCtx, func(tx *sql.Tx) error {
			if err := f.stageEvent(tx, lowRaw, true, time.Now().UTC()); err != nil {
				return err
			}
			close(staged)
			select {
			case <-commit:
				return nil
			case <-firstCtx.Done():
				return firstCtx.Err()
			}
		})
	}()
	select {
	case <-staged:
	case err := <-finished:
		t.Fatalf("first transaction did not reach the barrier: %v", err)
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	f.publish(t, highRaw, true, time.Now().UTC())
	firstPage := read(pull, beforeSplit, highRaw)
	read(pull, checkpoint.Cursor, highRaw)
	idle := read(pull, firstPage, "")
	mustOpenPlatform(t, f.service.EnqueueWebhookDeliveries(f.ctx))

	close(commit)
	mustOpenPlatform(t, <-finished)
	lastPage := read(pull, idle, lowRaw)
	read(pull, lastPage, "")

	mustOpenPlatform(t, f.service.EnqueueWebhookDeliveries(f.ctx))
	mustOpenPlatform(t, f.service.EnqueueWebhookDeliveries(f.ctx))
	var lowPosition, highPosition, lowSequence, highSequence int64
	mustOpenPlatform(t, f.db.QueryRowContext(f.ctx, `SELECT low.position, high.position, first.stream_sequence, second.stream_sequence
		FROM event_outbox low JOIN event_log_positions first ON first.event_id = low.event_id
		CROSS JOIN event_outbox high JOIN event_log_positions second ON second.event_id = high.event_id
		WHERE low.event_id = $1 AND high.event_id = $2`, lowRaw, highRaw).Scan(&lowPosition, &highPosition, &lowSequence, &highSequence))
	if lowPosition >= highPosition || lowSequence != highSequence+1 {
		t.Fatalf("fixture did not invert raw positions and commit order: positions %d/%d, sequences %d/%d", lowPosition, highPosition, lowSequence, highSequence)
	}
	var count int
	var deliveryPosition, progress int64
	mustOpenPlatform(t, f.db.QueryRowContext(f.ctx, `SELECT count(*),
			max(outbox_position) FILTER (WHERE event_id = $3),
			(SELECT position FROM event_webhook_dispatch_progress WHERE (tenant_id, subscription_id) = ($1, $2))
			FROM event_webhook_deliveries WHERE (tenant_id, subscription_id) = ($1, $2)`,
		f.owner.TenantID(), hook.ID, lowRaw).Scan(&count, &deliveryPosition, &progress))
	if count != 3 || progress != lowSequence || deliveryPosition != lowPosition {
		t.Fatalf("webhook delivered %d events, advanced to sequence %d, and recorded position %d, want 3, %d, and %d",
			count, progress, deliveryPosition, lowSequence, lowPosition)
	}

	latePull := f.subscribe(t, "")
	lateHook := f.subscribe(t, endpoint)
	read(latePull, latePull.StartCursor, "")
	execOpenPlatform(t, f.ctx, f.db, `DELETE FROM event_log_positions WHERE (scope_kind,event_id)=('project',$1)`, lowRaw)
	const afterEnrollment = "written-after-enrollment"
	f.publish(t, afterEnrollment, true, time.Now().UTC())
	read(latePull, latePull.StartCursor, afterEnrollment)
	for range 4 {
		mustOpenPlatform(t, f.service.EnqueueWebhookDeliveries(f.ctx))
	}
	for _, expected := range []struct {
		id    string
		count int
	}{{hook.ID, 4}, {lateHook.ID, 1}} {
		mustOpenPlatform(t, f.db.QueryRowContext(f.ctx, `SELECT count(*) FROM event_webhook_deliveries
			WHERE (tenant_id, subscription_id) = ($1, $2)`, f.owner.TenantID(), expected.id).Scan(&count))
		if count != expected.count {
			t.Fatalf("webhook %s has %d deliveries after its watermark event was pruned, want %d", expected.id, count, expected.count)
		}
	}

	mustOpenPlatform(t, f.service.RemoveApplicationProjectGrant(f.ctx, f.owner, "revoke-after-reordered-commit", f.installation, f.project))
	_, err = f.service.EventSubscriptionEvents(f.ctx, f.reader, pull.ID, openplatformbiz.EventFeedQuery{Cursor: lastPage})
	requireOpenPlatformError(t, err, http.StatusGone, "event_subscription_revoked")
	lease, err := f.service.LeaseWebhookDelivery(f.ctx)
	mustOpenPlatform(t, err)
	if lease != nil {
		t.Fatalf("a revoked webhook was still deliverable: %+v", lease)
	}
}

func TestSubscriptionActivationWaitsForProjectStreamFenceOnPostgres(t *testing.T) {
	f := newEventTestFixture(t)
	input := openplatformbiz.CreateEventSubscriptionInput{InstallationID: f.installation, ProjectID: f.project,
		EventTypes: []string{publishedConfigEvent}}
	for _, mode := range []string{"pull", "webhook"} {
		t.Run(mode, func(t *testing.T) {
			activate := func(ctx context.Context) (openplatformbiz.EventSubscription, error) {
				return f.service.CreateEventSubscription(ctx, f.reader, input)
			}
			if mode == "webhook" {
				hook := input
				hook.EndpointURL = "https://events.example.test/hooks"
				hook.SigningSeed = bytes.Repeat([]byte{7}, 32)
				pending, err := f.service.CreateEventSubscription(f.ctx, f.reader, hook)
				mustOpenPlatform(t, err)
				prepared, err := f.service.PrepareWebhookVerification(f.ctx, f.reader, pending.ID)
				mustOpenPlatform(t, err)
				activate = func(ctx context.Context) (openplatformbiz.EventSubscription, error) {
					return f.service.ActivateVerifiedWebhook(ctx, f.reader, prepared)
				}
			}
			ctx, cancel := context.WithTimeout(f.ctx, 8*time.Second)
			defer cancel()
			fence, err := f.db.BeginTx(ctx, nil)
			mustOpenPlatform(t, err)
			defer fence.Rollback()
			var blocker int
			mustOpenPlatform(t, fence.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&blocker))
			head, err := outbox.LockProjectStream(ctx, fence, f.owner.TenantID(), f.project)
			mustOpenPlatform(t, err)
			if mode == "pull" && head != 0 {
				t.Fatalf("expected the initial stream fence to be at zero, got %d", head)
			}
			result := make(chan openplatformbiz.EventSubscription, 1)
			done := make(chan error, 1)
			go func() {
				subscription, err := activate(ctx)
				result <- subscription
				done <- err
			}()
			pgfixture.WaitForBlockedStatement(t, ctx, f.db, blocker, "INSERT INTO event_log_streams", done)
			mustOpenPlatform(t, fence.Commit())
			mustOpenPlatform(t, <-done)
			subscription := <-result
			var start int64
			mustOpenPlatform(t, f.db.QueryRowContext(ctx, `SELECT start_sequence FROM event_subscriptions WHERE (tenant_id,id)=($1,$2)`,
				f.owner.TenantID(), subscription.ID).Scan(&start))
			if start != head {
				t.Fatalf("activation stored sequence %d, want fenced head %d", start, head)
			}
			eventID := "event-after-" + mode + "-activation"
			f.publish(t, eventID, true, time.Now().UTC())
			page, err := f.service.EventSubscriptionEvents(ctx, f.reader, subscription.ID,
				openplatformbiz.EventFeedQuery{Cursor: subscription.StartCursor})
			mustOpenPlatform(t, err)
			if page.HasMore || len(page.Items) != 1 || page.Items[0].ID != eventID {
				t.Fatalf("expected only the event committed after activation, got %+v", page)
			}
		})
	}
}

type fixtureWebhookSender func(context.Context, string, string, []byte, []byte) (int, time.Duration, error)

func (sender fixtureWebhookSender) Send(ctx context.Context, endpoint, id string, secret, payload []byte) (int, time.Duration, error) {
	return sender(ctx, endpoint, id, secret, payload)
}

func TestWebhookQueueReplayAndArchiveOnPostgres(t *testing.T) {
	f := newEventTestFixture(t)
	const endpoint = "https://events.example.test/hooks"
	sub := f.subscribe(t, endpoint)
	f.publish(t, "first-delivery", true, time.Now().UTC())

	job, err := f.service.LeaseWebhookDelivery(f.ctx)
	mustOpenPlatform(t, err)
	if job == nil || job.Event.ID != "first-delivery" || job.Attempt != 1 {
		t.Fatalf("unexpected initial delivery: %+v", job)
	}
	mustOpenPlatform(t, f.service.FinishWebhookDelivery(f.ctx, *job, webhookbiz.DeliveryResult{StatusCode: http.StatusBadRequest}))
	replayed, err := f.service.ReplayWebhookDelivery(f.ctx, f.reader, sub.ID, job.ID)
	mustOpenPlatform(t, err)
	if replayed.ID != job.ID || replayed.Status != "pending" || replayed.AttemptCount != 1 {
		t.Fatalf("failed delivery did not retain identity and attempt history: %+v", replayed)
	}
	mustOpenPlatform(t, f.service.FinishWebhookDelivery(f.ctx, *job, webhookbiz.DeliveryResult{StatusCode: http.StatusNoContent}))
	called := 0
	master := bytes.Repeat([]byte{3}, 32)
	sender := fixtureWebhookSender(func(_ context.Context, gotEndpoint, id string, secret, payload []byte) (int, time.Duration, error) {
		called++
		if gotEndpoint != endpoint || id != job.ID || !bytes.Equal(secret, webhookbiz.DeriveSecret(master, sub.ID, job.SigningSeed)) ||
			!bytes.Contains(payload, []byte("first-delivery")) {
			t.Fatal("delivery did not preserve endpoint, identity, signing input or event")
		}
		return http.StatusNoContent, 0, nil
	})
	worked, err := f.service.DeliverNextWebhook(f.ctx, sender, master)
	mustOpenPlatform(t, err)
	if !worked || called != 1 {
		t.Fatalf("replay was delivered %d times (worked=%t)", called, worked)
	}

	f.publish(t, "expired-delivery", true, time.Now().UTC())
	expired, err := f.service.LeaseWebhookDelivery(f.ctx)
	mustOpenPlatform(t, err)
	if expired == nil || expired.Event.ID != "expired-delivery" {
		t.Fatalf("unexpected expiring delivery: %+v", expired)
	}
	execOpenPlatform(t, f.ctx, f.db, `UPDATE event_webhook_deliveries
		SET lease_expires_at=statement_timestamp()-interval '10 seconds', deadline_at=statement_timestamp()-interval '1 second'
		WHERE (tenant_id,subscription_id,id)=($1,$2,$3)`, f.owner.TenantID(), sub.ID, expired.ID)
	mustOpenPlatform(t, f.service.ArchiveWebhookDeliveries(f.ctx))
	page, err := f.service.WebhookDeliveries(f.ctx, f.reader, sub.ID, openplatformbiz.WebhookDeliveryQuery{Limit: 10})
	mustOpenPlatform(t, err)
	byID := map[string]openplatformbiz.WebhookDelivery{}
	for _, delivery := range page.Items {
		byID[delivery.ID] = delivery
	}
	if len(byID) != 2 || byID[job.ID].Status != "delivered" || byID[job.ID].AttemptCount != 2 ||
		byID[expired.ID].Status != "failed" || byID[expired.ID].FailureReason != "retry_window_exhausted" ||
		byID[expired.ID].FinishedAt == nil {
		t.Fatalf("archive did not preserve delivered and terminal history: %+v", page)
	}
}

func TestWebhookEnqueueCommitsOnlyValidPrefixOnPostgres(t *testing.T) {
	f := newEventTestFixture(t)
	sub := f.subscribe(t, "https://events.example.test/hooks")
	f.publish(t, "valid-prefix", true, time.Now().UTC())
	f.publish(t, "bad-envelope", true, "invalid-time")
	if err := f.service.EnqueueWebhookDeliveries(f.ctx); err == nil {
		t.Fatal("malformed customer projection did not report a diagnostic")
	}
	var position int64
	var deliveries int
	mustOpenPlatform(t, f.db.QueryRowContext(f.ctx, `SELECT
		(SELECT position FROM event_webhook_dispatch_progress WHERE (tenant_id,subscription_id)=($1,$2)),
		(SELECT count(*) FROM event_webhook_deliveries WHERE (tenant_id,subscription_id,event_id)=($1,$2,'valid-prefix'))`,
		f.owner.TenantID(), sub.ID).Scan(&position, &deliveries))
	var expected int64
	mustOpenPlatform(t, f.db.QueryRowContext(f.ctx, `SELECT stream_sequence FROM event_log_positions
		WHERE (scope_kind, event_id) = ('project', 'valid-prefix')`).Scan(&expected))
	if deliveries != 1 || position != expected {
		t.Fatalf("valid prefix and its cursor were not committed before the diagnostic: rows=%d position=%d expected=%d", deliveries, position, expected)
	}
}

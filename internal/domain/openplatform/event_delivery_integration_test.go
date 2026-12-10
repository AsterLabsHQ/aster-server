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

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/openplatform"
	"ones.local/backend/internal/eventkit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/testworld/pgfixture"
	"ones.local/backend/internal/webhook"
)

const publishedConfigEvent = "project.config_published"

type eventTestFixture struct {
	ctx          context.Context
	db           *sql.DB
	service      *openplatform.Service
	owner        authz.Subject
	reader       openplatform.EventActor
	bearer       authz.InstallationBearer
	installation string
	project      string
}

func newEventTestFixture(t *testing.T) eventTestFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	conn := pgfixture.Open(t, ctx)
	service := openplatform.NewService(platformdb.NewTxManager(conn))
	const tenant, project = "events-tenant", "events-project"
	seedOpenPlatformTenant(t, ctx, conn, tenant)
	owner := seedOpenPlatformMember(t, ctx, conn, tenant, "owner", true)
	seedOpenPlatformProject(t, ctx, conn, owner, project)
	execOpenPlatform(t, ctx, conn, `INSERT INTO project_config_revisions (tenant_id,project_id,revision,snapshot,definition)
		VALUES ($1,$2,1,'{}','{}')`, tenant, project)
	scopes := []string{"events:read", "events:manage"}
	app, err := service.CreateApplication(ctx, owner, "create-events-app", openplatform.CreateApplicationInput{Name: "Event fixtures", Scopes: scopes})
	mustOpenPlatform(t, err)
	credential, err := service.InstallApplication(ctx, owner, "install-events-app",
		openplatform.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	mustOpenPlatform(t, err)
	id := credential.Installation.ID
	_, err = service.SetApplicationProjectGrant(ctx, owner, "grant-events-project", id, project, "viewer")
	mustOpenPlatform(t, err)
	token, err := service.IssueApplicationToken(ctx, credential.ClientID, credential.ClientSecret, nil)
	mustOpenPlatform(t, err)
	bearer, err := service.ResolveApplicationToken(ctx, token.AccessToken)
	mustOpenPlatform(t, err)
	return eventTestFixture{ctx: ctx, db: conn, service: service, owner: owner, reader: openplatform.EventActor{Subject: bearer.Subject(), Bearer: bearer},
		bearer: bearer, installation: id, project: project}
}

func (f eventTestFixture) publish(t *testing.T, eventID string, visible bool, occurredAt any) {
	t.Helper()
	event, err := json.Marshal(map[string]any{
		"event_id": eventID, "tenant_id": f.owner.TenantID(), "project_id": f.project, "type": publishedConfigEvent,
		"schema_version": 1, "occurred_at": occurredAt, "resource": map[string]any{"type": "project_config", "id": f.project, "revision": 1},
		"data": map[string]int{"revision": 1},
	})
	mustOpenPlatform(t, err)
	mustOpenPlatform(t, platformdb.NewTxManager(f.db).ReadWrite(f.ctx, func(tx *sql.Tx) error {
		if err := eventkit.AppendProjectAuditAndOutboxTx(f.ctx, tx, eventkit.ProjectAuditAndOutboxEntry{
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
		_, err := tx.ExecContext(f.ctx, `UPDATE event_outbox SET customer_visible = false WHERE event_id = $1`, eventID)
		return err
	}))
}
func (f eventTestFixture) subscribe(t *testing.T, endpoint string) openplatform.EventSubscription {
	t.Helper()
	input := openplatform.CreateEventSubscriptionInput{InstallationID: f.installation, ProjectID: f.project,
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
	read := func(actor openplatform.EventActor, cursor string) (openplatform.EventFeedPage, error) {
		return f.service.EventSubscriptionEvents(f.ctx, actor, pull.ID, openplatform.EventFeedQuery{Limit: 1, Cursor: cursor})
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
	_, err = read(openplatform.EventActor{Subject: f.owner}, actual.NextCursor)
	requireOpenPlatformError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = read(openplatform.EventActor{Subject: f.bearer.Subject()}, checkpoint.Cursor)
	requireOpenPlatformError(t, err, http.StatusUnauthorized, "invalid_token")

	mustOpenPlatform(t, f.service.RemoveApplicationProjectGrant(f.ctx, f.owner, "revoke-events", f.installation, f.project))
	_, err = f.service.SetApplicationProjectGrant(f.ctx, f.owner, "regrant-events", f.installation, f.project, "viewer")
	mustOpenPlatform(t, err)
	_, err = read(f.reader, actual.NextCursor)
	requireOpenPlatformError(t, err, http.StatusGone, "event_subscription_revoked")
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
	mustOpenPlatform(t, f.service.FinishWebhookDelivery(f.ctx, *job, webhook.DeliveryResult{StatusCode: http.StatusBadRequest}))
	replayed, err := f.service.ReplayWebhookDelivery(f.ctx, f.reader, sub.ID, job.ID)
	mustOpenPlatform(t, err)
	if replayed.ID != job.ID || replayed.Status != "pending" || replayed.AttemptCount != 1 {
		t.Fatalf("failed delivery did not retain identity and attempt history: %+v", replayed)
	}
	mustOpenPlatform(t, f.service.FinishWebhookDelivery(f.ctx, *job, webhook.DeliveryResult{StatusCode: http.StatusNoContent}))
	called := 0
	master := bytes.Repeat([]byte{3}, 32)
	sender := fixtureWebhookSender(func(_ context.Context, gotEndpoint, id string, secret, payload []byte) (int, time.Duration, error) {
		called++
		if gotEndpoint != endpoint || id != job.ID || !bytes.Equal(secret, webhook.DeriveSecret(master, sub.ID, job.SigningSeed)) ||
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
	page, err := f.service.WebhookDeliveries(f.ctx, f.reader, sub.ID, openplatform.WebhookDeliveryQuery{Limit: 10})
	mustOpenPlatform(t, err)
	byID := map[string]openplatform.WebhookDelivery{}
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
	mustOpenPlatform(t, f.db.QueryRowContext(f.ctx, `SELECT position FROM event_outbox WHERE event_id='valid-prefix'`).Scan(&expected))
	if deliveries != 1 || position != expected {
		t.Fatalf("valid prefix and its cursor were not committed before the diagnostic: rows=%d position=%d expected=%d", deliveries, position, expected)
	}
}

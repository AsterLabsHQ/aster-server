package openplatform_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	webhookbiz "github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/webhook"
)

func TestWebhookSubscriptionCapacityReservesPendingVerificationOnPostgres(t *testing.T) {
	f := newEventTestFixture(t)
	const installLimit = 32
	admin := openplatformbiz.EventActor{Subject: f.owner}
	create := func(installation, endpoint string) (openplatformbiz.EventSubscription, error) {
		input := openplatformbiz.CreateEventSubscriptionInput{
			InstallationID: installation, ProjectID: f.project,
			EventTypes: []string{publishedConfigEvent}, EndpointURL: endpoint,
		}
		if endpoint != "" {
			input.SigningSeed = bytes.Repeat([]byte{7}, 32)
		}
		return f.service.CreateEventSubscription(f.ctx, admin, input)
	}
	newInstallation := func(index int) string {
		t.Helper()
		scopes := []string{"events:read", "events:manage"}
		name := fmt.Sprintf("Webhook capacity %d", index)
		app, err := f.service.CreateApplication(f.ctx, f.owner, "new-"+name, openplatformbiz.CreateApplicationInput{Name: name, Scopes: scopes})
		mustOpenPlatform(t, err)
		credential, err := f.service.InstallApplication(f.ctx, f.owner, "install-"+name,
			openplatformbiz.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
		mustOpenPlatform(t, err)
		_, err = f.service.PutApplicationProjectGrant(f.ctx, f.owner, "grant-"+name, credential.Installation.ID, f.project, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
		mustOpenPlatform(t, err)
		return credential.Installation.ID
	}
	const endpoint = "https://events.example.test/hooks"
	var reserved openplatformbiz.EventSubscription
	for range installLimit - 1 {
		sub, err := create(f.installation, endpoint)
		mustOpenPlatform(t, err)
		reserved = sub
	}
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := create(f.installation, endpoint)
			results <- err
		}()
	}
	accepted, limited := 0, 0
	for range 2 {
		err := <-results
		if err == nil {
			accepted++
		} else if problem, ok := errs.As(err); ok && problem.Code == "webhook_installation_subscription_limit" {
			limited++
		} else {
			t.Fatalf("unexpected capacity result: %v", err)
		}
	}
	if accepted != 1 || limited != 1 {
		t.Fatalf("concurrent final slot allowed %d and limited %d", accepted, limited)
	}
	if _, err := create(f.installation, ""); err != nil {
		t.Fatalf("pull subscription was counted in the webhook capacity: %v", err)
	}
	second := newInstallation(2)
	for range installLimit {
		_, err := create(second, endpoint)
		mustOpenPlatform(t, err)
	}
	third := newInstallation(3)
	_, err := create(third, endpoint)
	requireOpenPlatformError(t, err, http.StatusConflict, "webhook_project_subscription_limit")
	mustOpenPlatform(t, f.service.DeleteEventSubscription(f.ctx, admin, reserved.ID))
	_, err = create(third, endpoint)
	mustOpenPlatform(t, err)
}

func TestWebhookDeliveryDueTimeSurvivesLeaseTakeoverOnPostgres(t *testing.T) {
	f := newEventTestFixture(t)
	sub := f.subscribe(t, "https://events.example.test/hooks")
	f.publish(t, "due-time", true, time.Now().UTC())
	mustOpenPlatform(t, f.service.EnqueueWebhookDeliveries(f.ctx))
	tenant := f.owner.TenantID()
	age := func(status string, minutes int) time.Time {
		t.Helper()
		var due time.Time
		mustOpenPlatform(t, f.db.QueryRowContext(f.ctx, `UPDATE event_webhook_deliveries
			SET next_attempt_at=statement_timestamp()-$4::integer*interval '1 minute'
			WHERE (tenant_id,subscription_id,status)=($1,$2,$3) RETURNING next_attempt_at`,
			tenant, sub.ID, status, minutes).Scan(&due))
		return due
	}
	claim := func(attempt int, due time.Time) *openplatform.WebhookJob {
		t.Helper()
		job, err := f.service.LeaseWebhookDelivery(f.ctx)
		mustOpenPlatform(t, err)
		if job == nil || job.Attempt != attempt {
			t.Fatalf("expected lease at attempt %d", attempt)
		}
		var valid bool
		mustOpenPlatform(t, f.db.QueryRowContext(f.ctx, `SELECT next_attempt_at IS NULL
			AND last_due_at IS NOT DISTINCT FROM $4::timestamptz AND last_due_at < last_attempt_at
			AND lease_expires_at=last_attempt_at+$5::integer*interval '1 second'
			FROM event_webhook_deliveries WHERE (tenant_id,subscription_id,id)=($1,$2,$3) AND status='leased'`,
			tenant, sub.ID, job.ID, due, int(webhook.DeliveryLeaseDuration/time.Second)).Scan(&valid))
		if !valid {
			t.Fatalf("attempt %d lost its due time or claim time", attempt)
		}
		return job
	}
	initialDue := age("pending", 5)
	first := claim(1, initialDue)
	execOpenPlatform(t, f.ctx, f.db, `UPDATE event_webhook_deliveries
		SET lease_expires_at=statement_timestamp()-interval '1 second'
		WHERE (tenant_id,subscription_id,id)=($1,$2,$3)`, tenant, sub.ID, first.ID)
	reclaimed := claim(2, initialDue)
	mustOpenPlatform(t, f.service.FinishWebhookDelivery(f.ctx, *reclaimed, webhookbiz.DeliveryResult{StatusCode: http.StatusTooManyRequests}))
	retry := claim(3, age("retrying", 1))
	mustOpenPlatform(t, f.service.FinishWebhookDelivery(f.ctx, *retry, webhookbiz.DeliveryResult{StatusCode: http.StatusNoContent}))
}

func TestWebhookDeliveryRetriesLostResponseOnPostgres(t *testing.T) {
	f := newEventTestFixture(t)
	const eventID = "committed-without-ack"
	sub := f.subscribe(t, "https://events.example.test/hooks")
	f.publish(t, eventID, true, time.Now().UTC())

	// The receiver commits once per delivery ID. The first response is lost
	// after commit, so a duplicate must be acknowledged without reapplying it.
	committed := map[string][]byte{}
	var attempts int
	receiver := fixtureWebhookSender(func(_ context.Context, _ string, id string, _ []byte, payload []byte) (int, time.Duration, error) {
		attempts++
		var event openplatformbiz.SubscriptionEvent
		mustOpenPlatform(t, json.Unmarshal(payload, &event))
		if id == "" || id == eventID || event.ID != eventID {
			t.Fatalf("unexpected delivery %q for event %q", id, event.ID)
		}
		if original, duplicate := committed[id]; duplicate {
			if !bytes.Equal(original, payload) {
				t.Fatal("retry changed the committed event")
			}
			return http.StatusNoContent, 0, nil
		}
		committed[id] = bytes.Clone(payload)
		return 0, 0, io.ErrUnexpectedEOF
	})
	master := bytes.Repeat([]byte{3}, 32)
	deliver := func(worker *openplatform.Service) openplatformbiz.WebhookDelivery {
		t.Helper()
		worked, err := worker.DeliverNextWebhook(f.ctx, receiver, master)
		mustOpenPlatform(t, err)
		if !worked {
			t.Fatal("expected a due webhook delivery")
		}
		page, err := f.service.WebhookDeliveries(f.ctx, f.reader, sub.ID, openplatformbiz.WebhookDeliveryQuery{})
		mustOpenPlatform(t, err)
		if len(page.Items) != 1 || page.Items[0].EventID != eventID {
			t.Fatalf("expected one delivery for the published event: %+v", page)
		}
		return page.Items[0]
	}

	first := deliver(f.service)
	if attempts != 1 || committed[first.ID] == nil || first.Status != "retrying" || first.AttemptCount != 1 ||
		first.FailureReason != "network_error" || first.LastStatusCode != 0 || first.FinishedAt != nil ||
		first.NextAttemptAt == nil || first.LastAttemptAt == nil || !first.NextAttemptAt.After(*first.LastAttemptAt) {
		t.Fatalf("lost response did not schedule a retry after receiver commit: %+v", first)
	}
	// Advance only this retry's due time and let another worker pick it up.
	execOpenPlatform(t, f.ctx, f.db, `UPDATE event_webhook_deliveries SET next_attempt_at=statement_timestamp()
		WHERE (tenant_id,subscription_id,id)=($1,$2,$3) AND status='retrying'`, f.owner.TenantID(), sub.ID, first.ID)
	replica := openplatform.NewService(platformdb.NewTxManager(f.db))
	final := deliver(replica)
	if final.ID != first.ID || final.Status != "delivered" || final.AttemptCount != 2 || final.LastStatusCode != http.StatusNoContent ||
		final.FailureReason != "" || final.NextAttemptAt != nil || final.FinishedAt == nil {
		t.Fatalf("duplicate acknowledgement did not settle the original delivery: %+v", final)
	}
	worked, err := f.service.DeliverNextWebhook(f.ctx, receiver, master)
	mustOpenPlatform(t, err)
	if worked || attempts != 2 || len(committed) != 1 {
		t.Fatalf("expected two attempts, one receiver commit and an empty queue: attempts=%d commits=%d worked=%t", attempts, len(committed), worked)
	}
}

func TestWebhookDeliveryTenantIsolationAndExpiredLeaseRecoveryOnPostgres(t *testing.T) {
	slow := newEventTestFixture(t)
	fast := newEventTenantTestFixture(t, slow.ctx, slow.db, "events-tenant-z", "fast-project")
	slow.subscribe(t, "https://slow.example.test/hooks")
	fast.subscribe(t, "https://fast.example.test/hooks")
	slow.publish(t, "slow-head", true, time.Now().UTC())
	slow.publish(t, "slow-tail", true, time.Now().UTC())
	fast.publish(t, "fast-head", true, time.Now().UTC())
	for range 2 {
		mustOpenPlatform(t, slow.service.EnqueueWebhookDeliveries(slow.ctx))
	}
	first, err := slow.service.LeaseWebhookDelivery(slow.ctx)
	mustOpenPlatform(t, err)
	if first == nil || first.Event.ID != "slow-head" {
		t.Fatalf("first due tenant did not get its turn: %+v", first)
	}

	transportStarted := make(chan struct{})
	releaseSlow := make(chan struct{})
	slowDone := make(chan error, 1)
	go func() {
		slowDone <- slow.service.SendWebhookDelivery(slow.ctx, fixtureWebhookSender(func(ctx context.Context,
			endpoint, id string, secret, payload []byte,
		) (int, time.Duration, error) {
			close(transportStarted)
			select {
			case <-releaseSlow:
				return http.StatusNoContent, 0, nil
			case <-ctx.Done():
				return 0, 0, ctx.Err()
			}
		}), bytes.Repeat([]byte{3}, 32), *first)
	}()
	select {
	case <-transportStarted:
	case err := <-slowDone:
		t.Fatalf("slow sender never started: %v", err)
	case <-slow.ctx.Done():
		t.Fatal(slow.ctx.Err())
	}

	replica := openplatform.NewService(platformdb.NewTxManager(slow.db))
	healthy, err := replica.LeaseWebhookDelivery(slow.ctx)
	mustOpenPlatform(t, err)
	if healthy == nil || healthy.Event.ID != "fast-head" {
		t.Fatalf("slow route held up a different tenant: %+v", healthy)
	}
	mustOpenPlatform(t, replica.FinishWebhookDelivery(slow.ctx, *healthy, webhookbiz.DeliveryResult{StatusCode: http.StatusNoContent}))
	if extra, err := replica.LeaseWebhookDelivery(slow.ctx); err != nil || extra != nil {
		t.Fatalf("another instance exceeded the route's in-flight bound: %+v, %v", extra, err)
	}

	expire := func() {
		t.Helper()
		execOpenPlatform(t, slow.ctx, slow.db, `UPDATE event_webhook_deliveries
			SET lease_expires_at=statement_timestamp()-interval '1 second'
			WHERE (tenant_id,subscription_id,id)=($1,$2,$3)`, first.TenantID, first.SubscriptionID, first.ID)
	}
	previous := first
	for attempt := 2; attempt <= 3; attempt++ {
		expire()
		candidate, err := replica.LeaseWebhookDelivery(slow.ctx)
		mustOpenPlatform(t, err)
		if candidate == nil || candidate.ID != first.ID || candidate.Attempt != attempt || candidate.LeaseToken == previous.LeaseToken {
			t.Fatalf("recovered attempt %d changed delivery identity or reused lease: %+v", attempt, candidate)
		}
		mustOpenPlatform(t, slow.service.FinishWebhookDelivery(slow.ctx, *previous, webhookbiz.DeliveryResult{StatusCode: http.StatusNoContent}))
		ready, err := replica.CheckWebhookDelivery(slow.ctx, *candidate)
		mustOpenPlatform(t, err)
		if !ready {
			t.Fatalf("old completion invalidated recovered attempt %d", attempt)
		}
		previous = candidate
	}
	close(releaseSlow)
	mustOpenPlatform(t, <-slowDone)
	mustOpenPlatform(t, replica.FinishWebhookDelivery(slow.ctx, *previous, webhookbiz.DeliveryResult{StatusCode: http.StatusNoContent}))
	tail, err := slow.service.LeaseWebhookDelivery(slow.ctx)
	mustOpenPlatform(t, err)
	if tail == nil || tail.Event.ID != "slow-tail" {
		t.Fatalf("route did not continue after recovering the head: %+v", tail)
	}
}

func TestWebhookDeliveryTenantLimitSpansRoutesAndReplicasOnPostgres(t *testing.T) {
	f := newEventTestFixture(t)
	for range 3 {
		f.subscribe(t, "https://events.example.test/hooks")
	}
	f.publish(t, "shared-source", true, time.Now().UTC())
	for range 3 {
		mustOpenPlatform(t, f.service.EnqueueWebhookDeliveries(f.ctx))
	}
	replica := openplatform.NewService(platformdb.NewTxManager(f.db))
	first, err := f.service.LeaseWebhookDelivery(f.ctx)
	mustOpenPlatform(t, err)
	second, err := replica.LeaseWebhookDelivery(f.ctx)
	mustOpenPlatform(t, err)
	if first == nil || second == nil || first.SubscriptionID == second.SubscriptionID {
		t.Fatalf("tenant did not lease independent routes: %+v, %+v", first, second)
	}
	third, err := replica.LeaseWebhookDelivery(f.ctx)
	mustOpenPlatform(t, err)
	if third != nil {
		t.Fatalf("replica exceeded tenant in-flight limit: %+v", third)
	}
	mustOpenPlatform(t, f.service.FinishWebhookDelivery(f.ctx, *first, webhookbiz.DeliveryResult{StatusCode: http.StatusNoContent}))
	third, err = replica.LeaseWebhookDelivery(f.ctx)
	mustOpenPlatform(t, err)
	if third == nil || third.SubscriptionID == first.SubscriptionID || third.SubscriptionID == second.SubscriptionID {
		t.Fatalf("freeing one slot did not admit the pending route: %+v", third)
	}
}

func TestWebhookDeliveryPreflightConsumesLeaseBudgetOnPostgres(t *testing.T) {
	f := newEventTestFixture(t)
	f.subscribe(t, "https://events.example.test/hooks")
	f.publish(t, "preflight-expiry", true, time.Now().UTC())
	job, err := f.service.LeaseWebhookDelivery(f.ctx)
	mustOpenPlatform(t, err)
	if job == nil {
		t.Fatal("missing delivery to lease")
	}
	var expiresAt time.Time
	mustOpenPlatform(t, f.db.QueryRowContext(f.ctx, `UPDATE event_webhook_deliveries
		SET lease_expires_at=clock_timestamp()+interval '2 seconds'
		WHERE (tenant_id,subscription_id,id)=($1,$2,$3) RETURNING lease_expires_at`,
		job.TenantID, job.SubscriptionID, job.ID).Scan(&expiresAt))
	lock, err := f.db.BeginTx(f.ctx, nil)
	mustOpenPlatform(t, err)
	defer lock.Rollback()
	_, err = lock.ExecContext(f.ctx, `LOCK TABLE event_webhook_deliveries IN ACCESS EXCLUSIVE MODE`)
	mustOpenPlatform(t, err)
	var blockerPID int
	mustOpenPlatform(t, lock.QueryRowContext(f.ctx, `SELECT pg_backend_pid()`).Scan(&blockerPID))

	attempt, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	called := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		done <- f.service.SendWebhookDelivery(attempt, fixtureWebhookSender(func(context.Context,
			string, string, []byte, []byte,
		) (int, time.Duration, error) {
			called <- struct{}{}
			return http.StatusNoContent, 0, nil
		}), bytes.Repeat([]byte{3}, 32), *job)
	}()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		var startedBeforeExpiry, leaseExpired bool
		mustOpenPlatform(t, f.db.QueryRowContext(attempt, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND query_start < $2
			AND $1 = ANY(pg_blocking_pids(pid))
		), clock_timestamp() >= $2`, blockerPID, expiresAt).Scan(&startedBeforeExpiry, &leaseExpired))
		if leaseExpired && startedBeforeExpiry {
			break
		}
		select {
		case <-poll.C:
		case <-attempt.Done():
			t.Fatal("sender preflight did not wait across the lease expiration")
		}
	}
	mustOpenPlatform(t, lock.Commit())
	mustOpenPlatform(t, <-done)
	select {
	case <-called:
		t.Fatal("expired preflight reached the sender")
	default:
	}
	recovered, err := f.service.LeaseWebhookDelivery(f.ctx)
	mustOpenPlatform(t, err)
	if recovered == nil || recovered.ID != job.ID || recovered.LeaseToken == job.LeaseToken {
		t.Fatalf("expired preflight did not leave the original delivery recoverable: %+v", recovered)
	}
}

func TestWebhookDeliveryInFlightSenderUsesEarlierLeaseDeadlineOnPostgres(t *testing.T) {
	f := newEventTestFixture(t)
	f.subscribe(t, "https://events.example.test/hooks")
	f.publish(t, "transport-expiry", true, time.Now().UTC())
	job, err := f.service.LeaseWebhookDelivery(f.ctx)
	mustOpenPlatform(t, err)
	if job == nil {
		t.Fatal("missing delivery to lease")
	}
	execOpenPlatform(t, f.ctx, f.db, `UPDATE event_webhook_deliveries
		SET lease_expires_at=clock_timestamp()+interval '2 seconds'
		WHERE (tenant_id,subscription_id,id)=($1,$2,$3)`, job.TenantID, job.SubscriptionID, job.ID)
	attempt, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	parentDeadline, _ := attempt.Deadline()
	var senderDeadline time.Time
	var timedOut bool
	mustOpenPlatform(t, f.service.SendWebhookDelivery(attempt, fixtureWebhookSender(func(ctx context.Context,
		_, _ string, _, _ []byte,
	) (int, time.Duration, error) {
		senderDeadline, _ = ctx.Deadline()
		if senderDeadline.IsZero() || !senderDeadline.Before(parentDeadline) || time.Until(senderDeadline) > 2*time.Second {
			t.Fatalf("sender deadline %s did not fit inside the remaining lease", senderDeadline)
		}
		<-ctx.Done()
		timedOut = ctx.Err() == context.DeadlineExceeded
		return 0, 0, ctx.Err()
	}), bytes.Repeat([]byte{3}, 32), *job))
	if !timedOut || attempt.Err() != nil {
		t.Fatalf("sender did not time out independently of its worker: deadline=%s, attempt=%v", senderDeadline, attempt.Err())
	}
}

func TestWebhookDeliveryCircuitUsesDetachedTimeoutSettlementOnPostgres(t *testing.T) {
	f := newEventTestFixture(t)
	sub := f.subscribe(t, "https://slow.example.test/hooks")
	f.publish(t, "timeout-delivery", true, time.Now().UTC())
	replica := openplatform.NewService(platformdb.NewTxManager(f.db))
	const queue = "webhook_delivery"
	var deliveryID string
	for i := 1; i <= 3; i++ {
		job, err := f.service.LeaseWebhookDelivery(f.ctx)
		mustOpenPlatform(t, err)
		if job == nil || job.Attempt != i {
			t.Fatalf("unexpected lease for timeout %d: %+v", i, job)
		}
		deliveryID = job.ID
		attempt, cancel := context.WithCancel(f.ctx)
		err = f.service.SendWebhookDelivery(attempt, fixtureWebhookSender(func(context.Context,
			string, string, []byte, []byte,
		) (int, time.Duration, error) {
			cancel()
			return 0, 0, context.DeadlineExceeded
		}), bytes.Repeat([]byte{3}, 32), *job)
		cancel()
		mustOpenPlatform(t, err)

		var status string
		var timeouts int
		var blocked bool
		mustOpenPlatform(t, f.db.QueryRowContext(f.ctx, `SELECT d.status,s.consecutive_timeouts,
			COALESCE(s.blocked_until > clock_timestamp(),false)
			FROM event_webhook_deliveries d JOIN job_delivery_scopes s
			ON (s.tenant_id,s.route_key)=(d.tenant_id,d.subscription_id)
			WHERE (d.tenant_id,d.subscription_id,d.id,s.queue_kind)=($1,$2,$3,$4)`,
			f.owner.TenantID(), sub.ID, job.ID, queue).Scan(&status, &timeouts, &blocked))
		if status != "retrying" || timeouts != i || blocked != (i == 3) {
			t.Fatalf("timeout %d state: %s, %d consecutive, blocked=%t", i, status, timeouts, blocked)
		}
		execOpenPlatform(t, f.ctx, f.db, `UPDATE event_webhook_deliveries SET next_attempt_at=clock_timestamp()
			WHERE (tenant_id,subscription_id,id)=($1,$2,$3)`, f.owner.TenantID(), sub.ID, job.ID)
	}
	if job, err := replica.LeaseWebhookDelivery(f.ctx); err != nil || job != nil {
		t.Fatalf("other replica ignored durable circuit: %+v, %v", job, err)
	}
	execOpenPlatform(t, f.ctx, f.db, `UPDATE job_delivery_scopes SET blocked_until = clock_timestamp() - interval '1 second'
		WHERE (queue_kind,tenant_id,route_key)=($1,$2,$3)`, queue, f.owner.TenantID(), sub.ID)
	probe, err := replica.LeaseWebhookDelivery(f.ctx)
	mustOpenPlatform(t, err)
	if probe == nil || probe.ID != deliveryID || probe.Attempt != 4 {
		t.Fatalf("cooled route did not retry the same delivery: %+v", probe)
	}
	mustOpenPlatform(t, replica.FinishWebhookDelivery(f.ctx, *probe, webhookbiz.DeliveryResult{StatusCode: http.StatusNoContent}))
	var reset bool
	mustOpenPlatform(t, f.db.QueryRowContext(f.ctx, `SELECT consecutive_timeouts=0 AND blocked_until IS NULL
		FROM job_delivery_scopes WHERE (queue_kind,tenant_id,route_key)=($1,$2,$3)`, queue, f.owner.TenantID(), sub.ID).Scan(&reset))
	if !reset {
		t.Fatal("successful recovery probe did not reset the circuit")
	}
}

func TestWebhookClaimSettlesOnlySelectedDueCandidatesOnPostgres(t *testing.T) {
	f := newEventTestFixture(t)
	sub := f.subscribe(t, "https://events.example.test/hooks")
	const (
		expiredID = "worker-expired"
		revokedID = "worker-expired-and-withdrawn"
		readyID   = "worker-ready"
		tailID    = "worker-withdrawn-after-ready"
	)
	for _, eventID := range []string{expiredID, revokedID, readyID, tailID} {
		f.publish(t, eventID, true, time.Now().UTC())
	}
	for _, eventID := range []string{expiredID, revokedID} {
		job, err := f.service.LeaseWebhookDelivery(f.ctx)
		mustOpenPlatform(t, err)
		if job == nil || job.Event.ID != eventID || job.Attempt != 1 {
			t.Fatalf("expected initial attempt for %s, got %+v", eventID, job)
		}
		if eventID == expiredID {
			mustOpenPlatform(t, f.service.FinishWebhookDelivery(f.ctx, *job, webhookbiz.DeliveryResult{StatusCode: http.StatusServiceUnavailable}))
		}
	}
	execOpenPlatform(t, f.ctx, f.db, `UPDATE event_webhook_deliveries
		SET lease_expires_at = CASE WHEN status='leased' THEN statement_timestamp()-interval '10 seconds' END,
			next_attempt_at = CASE WHEN status='retrying' THEN statement_timestamp()-interval '10 seconds' END,
			deadline_at = statement_timestamp()-interval '1 second'
		WHERE (tenant_id, subscription_id) = ($1, $2) AND event_id = ANY($3::text[])`,
		f.owner.TenantID(), sub.ID, []string{expiredID, revokedID})
	execOpenPlatform(t, f.ctx, f.db, `UPDATE event_outbox SET customer_visible = false
		WHERE (tenant_id, project_id) = ($1, $2) AND event_id = ANY($3::text[])`,
		f.owner.TenantID(), f.project, []string{revokedID, tailID})

	job, err := f.service.LeaseWebhookDelivery(f.ctx)
	mustOpenPlatform(t, err)
	if job == nil || job.Event.ID != readyID || job.Attempt != 1 {
		t.Fatalf("ready job was blocked by terminal candidates: %+v", job)
	}

	assertState := func(eventID, status, reason string, attempts int, finished bool) {
		t.Helper()
		var gotStatus, gotReason string
		var gotAttempts int
		var gotFinished, clearedLease bool
		mustOpenPlatform(t, f.db.QueryRowContext(f.ctx, `SELECT status, failure_reason, attempt_count,
			finished_at IS NOT NULL, lease_token IS NULL AND lease_expires_at IS NULL
			FROM event_webhook_deliveries WHERE (tenant_id, subscription_id, event_id) = ($1, $2, $3)`,
			f.owner.TenantID(), sub.ID, eventID).Scan(&gotStatus, &gotReason, &gotAttempts, &gotFinished, &clearedLease))
		if gotStatus != status || gotReason != reason || gotAttempts != attempts || gotFinished != finished || !clearedLease {
			t.Fatalf("%s settled to %s / %s with %d attempts, finished=%t, cleared lease=%t",
				eventID, gotStatus, gotReason, gotAttempts, gotFinished, clearedLease)
		}
	}
	assertState(expiredID, "failed", "retry_window_exhausted", 1, true)
	assertState(revokedID, "canceled", "authorization_revoked", 1, true)
	// A later invalid row has not been visited merely because an earlier row was leased.
	assertState(tailID, "pending", "", 0, false)

	mustOpenPlatform(t, f.service.FinishWebhookDelivery(f.ctx, *job, webhookbiz.DeliveryResult{StatusCode: http.StatusNoContent}))
	sender := fixtureWebhookSender(func(context.Context, string, string, []byte, []byte) (int, time.Duration, error) {
		t.Error("withdrawn event reached the sender")
		return http.StatusNoContent, 0, nil
	})
	worked, err := f.service.DeliverNextWebhook(f.ctx, sender, nil)
	mustOpenPlatform(t, err)
	if !worked {
		t.Fatal("terminalizing an invalid candidate did not count as queue progress")
	}
	assertState(readyID, "delivered", "", 1, true)
	assertState(tailID, "canceled", "authorization_revoked", 0, true)
	worked, err = f.service.DeliverNextWebhook(f.ctx, sender, nil)
	mustOpenPlatform(t, err)
	if worked {
		t.Fatal("empty poll reported queue progress")
	}
}

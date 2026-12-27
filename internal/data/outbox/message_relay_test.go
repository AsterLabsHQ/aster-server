package outbox_test

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestMessageRelayQueueOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	queue := outbox.NewService(platformdb.NewTxManager(db))
	lease := func(want eventbusbiz.Message, sequence int64, attempt int) eventbusbiz.MessageLease {
		t.Helper()
		got, err := queue.LeaseMessageRelay(ctx)
		must(t, err)
		if got == nil || got.EventID != want.ID || got.Destination != want.Destination ||
			got.TenantID != want.TenantID || got.Source != want.Source || got.PartitionKey != want.Key() ||
			got.StreamSequence != sequence || got.Attempt != attempt || got.Token == "" {
			t.Fatalf("expected %s on %s at %d, attempt %d", want.ID, want.Destination, sequence, attempt)
		}
		message, err := eventbusbiz.ParseRecord(got.Destination, got.Record)
		must(t, err)
		if message.ID != want.ID || string(message.Payload) != string(want.Payload) || got.Digest != got.Record.Digest() {
			t.Fatalf("incorrect outbox record for %s", want.ID)
		}
		return *got
	}
	idle := func() {
		t.Helper()
		got, err := queue.LeaseMessageRelay(ctx)
		must(t, err)
		if got != nil {
			t.Fatalf("unexpected lease for %s", got.EventID)
		}
	}
	reject := func(stale eventbusbiz.MessageLease) {
		t.Helper()
		complete, err := queue.CompleteMessageRelay(ctx, stale)
		must(t, err)
		retry, err := queue.RetryMessageRelay(ctx, stale)
		must(t, err)
		block, err := queue.BlockMessageRelay(ctx, stale, "invalid_headers")
		must(t, err)
		if complete || retry || block {
			t.Fatalf("settled stale lease for %s", stale.EventID)
		}
	}
	makeDue := func(held eventbusbiz.MessageLease) {
		t.Helper()
		_, err := db.ExecContext(ctx, `UPDATE message_relay_queue SET available_at = now() - interval '1 minute'
			WHERE event_id = $1 AND destination = $2`, held.EventID, held.Destination)
		must(t, err)
	}

	first, second := domainMessage("a"), domainMessage("a")
	other := first
	other.Destination = "aster.workitem.v2"
	other.Payload = []byte("other")
	must(t, commitMessages(ctx, db, first, second, other))
	locked, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer locked.Rollback()
	_, err = locked.ExecContext(ctx, `SELECT 1 FROM message_relay_queue
		WHERE event_id = $1 AND destination = $2 FOR UPDATE`, first.ID, first.Destination)
	must(t, err)
	independent := lease(other, 1, 1)
	idle()
	must(t, locked.Rollback())
	head := lease(first, 1, 1)
	idle()
	wrong := head
	wrong.Token = independent.Token
	reject(wrong)
	ok, err := queue.CompleteMessageRelay(ctx, independent)
	must(t, err)
	if !ok {
		t.Fatal("could not complete second destination")
	}
	makeDue(head)
	reject(head)
	reclaimed := lease(first, 1, 2)
	reject(head)
	ok, err = queue.RetryMessageRelay(ctx, reclaimed)
	must(t, err)
	if !ok {
		t.Fatal("could not retry reclaimed lease")
	}
	idle()
	makeDue(reclaimed)
	ok, err = queue.CompleteMessageRelay(ctx, lease(first, 1, 3))
	must(t, err)
	if !ok {
		t.Fatal("could not complete first destination")
	}

	blocked := lease(second, 2, 1)
	ok, err = queue.BlockMessageRelay(ctx, blocked, "invalid_headers")
	must(t, err)
	if !ok {
		t.Fatal("could not block second message")
	}
	var reason string
	must(t, db.QueryRowContext(ctx, `SELECT blocked_reason FROM message_relay_queue
		WHERE event_id = $1 AND blocked_at IS NOT NULL AND published_at IS NULL AND lease_token IS NULL`, second.ID).Scan(&reason))
	if reason != "invalid_headers" {
		t.Fatalf("blocked reason = %q", reason)
	}
	makeDue(blocked)
	free := domainMessage("b")
	must(t, commitMessages(ctx, db, domainMessage("a"), free))
	lease(free, 1, 1)
	idle()
}

func TestMessageRelayTraceOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	queue := outbox.NewService(platformdb.NewTxManager(db))
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		_ = tp.Shutdown(context.Background())
	})

	requestCtx, requestSpan := tp.Tracer("test").Start(ctx, "incoming.request")
	message := domainMessage("trace")
	err := commitMessages(requestCtx, db, message)
	requestSpan.End()
	must(t, err)
	var enqueue trace.SpanContext
	for _, span := range recorder.Ended() {
		if span.Name() == "event_message.enqueue" {
			enqueue = span.SpanContext()
		}
	}
	if !enqueue.IsValid() || enqueue.TraceID() != requestSpan.SpanContext().TraceID() {
		t.Fatalf("message enqueue did not continue the request trace: %+v", enqueue)
	}
	snapshot, err := queue.EventBacklogSnapshot(ctx)
	must(t, err)
	if snapshot.Relay.Count != 1 {
		t.Fatalf("pending messages = %d, want 1", snapshot.Relay.Count)
	}
	lease, err := queue.LeaseMessageRelay(ctx)
	must(t, err)
	if lease == nil || lease.EventID != message.ID || lease.StreamSequence != 1 {
		t.Fatalf("unexpected relay lease: %+v", lease)
	}
	origin := propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{
		"traceparent": lease.TraceParent, "tracestate": lease.TraceState,
	})
	if leased := trace.SpanContextFromContext(origin); leased.TraceID() != enqueue.TraceID() || leased.SpanID() != enqueue.SpanID() {
		t.Fatalf("relay lease lost the transaction trace across commit: %+v", leased)
	}
	if ok, err := queue.CompleteMessageRelay(ctx, *lease); err != nil || !ok {
		t.Fatalf("CompleteMessageRelay = %t, %v", ok, err)
	}
	snapshot, err = queue.EventBacklogSnapshot(ctx)
	must(t, err)
	if snapshot.Relay.Count != 0 || snapshot.Relay.OldestAgeSeconds != 0 {
		t.Fatalf("settled relay backlog = %+v", snapshot.Relay)
	}
}

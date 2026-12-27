package eventbus

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	"github.com/AsterLabsHQ/aster-server/test/testworld/logtest"
)

type messageTestQueue struct {
	lease                               eventbusbiz.MessageLease
	claims, completed, retried, blocked int
	reason                              string
	lost                                bool
}

func newMessageTestQueue(t *testing.T) *messageTestQueue {
	t.Helper()
	m := eventbusbiz.Message{
		Destination: eventbusbiz.ProjectStreamTopic, ID: "0190b6a0-0000-7000-8000-000000000001",
		Source: "urn:aster:workitem", Type: "io.aster.workitem.updated.v1",
		DataSchema: "urn:aster:schema:workitem:WorkItemUpdatedV1:1.2.0", Subject: "work_item/item-1",
		TenantID: "tenant", ProjectID: "project", OccurredAt: time.Unix(1, 0),
		Sequence: 7, Payload: []byte{0, 1, 2},
	}
	record, err := m.Record()
	if err != nil {
		t.Fatal(err)
	}
	return &messageTestQueue{lease: eventbusbiz.MessageLease{
		Destination: m.Destination, EventID: m.ID, TenantID: m.TenantID, Source: m.Source,
		PartitionKey: record.Key, StreamSequence: 1, Record: record, Digest: record.Digest(),
		Token: "first", Attempt: 1, TraceParent: "00-00000000000000000000000000000005-000000000000000a-01",
		TraceState: "example=value",
	}}
}

func (q *messageTestQueue) LeaseMessageRelay(context.Context) (*eventbusbiz.MessageLease, error) {
	q.claims++
	return &q.lease, nil
}

func (q *messageTestQueue) CompleteMessageRelay(context.Context, eventbusbiz.MessageLease) (bool, error) {
	q.completed++
	return !q.lost, nil
}

func (q *messageTestQueue) RetryMessageRelay(context.Context, eventbusbiz.MessageLease) (bool, error) {
	q.retried++
	return !q.lost, nil
}

func (q *messageTestQueue) BlockMessageRelay(_ context.Context, _ eventbusbiz.MessageLease, reason string) (bool, error) {
	q.blocked++
	q.reason = reason
	return !q.lost, nil
}

type messageTestPublisher func(context.Context, string, eventbusbiz.Record) error

func (p messageTestPublisher) Publish(ctx context.Context, topic string, record eventbusbiz.Record) error {
	return p(ctx, topic, record)
}

func TestMessageRelayRetriesAndPublishes(t *testing.T) {
	q := newMessageTestQueue(t)
	brokerErr := errors.New("topic missing")
	calls := 0
	publish := messageTestPublisher(func(ctx context.Context, topic string, record eventbusbiz.Record) error {
		calls++
		if topic != q.lease.Destination || record.Digest() != q.lease.Digest {
			t.Fatal("changed topic or record")
		}
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > eventbusbiz.PublishTimeout {
			t.Fatal("missing publish deadline")
		}
		if sc := trace.SpanContextFromContext(ctx); !sc.IsRemote() || sc.TraceState().Get("example") != "value" {
			t.Fatal("missing origin trace")
		}
		if calls == 1 {
			return brokerErr
		}
		return nil
	})
	if worked, err := relayNextMessage(t.Context(), q, publish); !worked || !errors.Is(err, brokerErr) || q.retried != 1 || q.completed != 0 {
		t.Fatalf("publish failure: worked=%t err=%v retries=%d completions=%d", worked, err, q.retried, q.completed)
	}
	q.lease.Token, q.lease.Attempt = "second", 2
	if worked, err := relayNextMessage(t.Context(), q, publish); !worked || err != nil || calls != 2 || q.completed != 1 || q.retried != 1 || q.blocked != 0 {
		t.Fatalf("retry: worked=%t err=%v calls=%d completions=%d", worked, err, calls, q.completed)
	}
}

func TestMessageRelayBlocksInvalidRecords(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*eventbusbiz.MessageLease)
		want   error
	}{
		{"metadata", func(l *eventbusbiz.MessageLease) { l.Record.Headers["ce_id"] = "bad" }, eventbusbiz.ErrMessageMetadata},
		{"identity", func(l *eventbusbiz.MessageLease) { l.EventID = "different" }, eventbusbiz.ErrMessageMetadata},
		{"headers", func(l *eventbusbiz.MessageLease) { delete(l.Record.Headers, "ce_time") }, eventbusbiz.ErrMessageHeaders},
		{"key", func(l *eventbusbiz.MessageLease) { l.Record.Key = "wrong" }, eventbusbiz.ErrMessageKey},
		{"size", func(l *eventbusbiz.MessageLease) { l.Record.Payload = make([]byte, eventbusbiz.MaxMessageBytes) }, eventbusbiz.ErrMessagePayload},
		{"digest", func(l *eventbusbiz.MessageLease) { l.Digest[0]++ }, eventbusbiz.ErrMessagePayload},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := newMessageTestQueue(t)
			tc.change(&q.lease)
			publish := messageTestPublisher(func(context.Context, string, eventbusbiz.Record) error {
				t.Fatal("invalid message reached publisher")
				return nil
			})
			worked, err := relayNextMessage(t.Context(), q, publish)
			if !worked || !errors.Is(err, tc.want) || q.reason != tc.want.Error() || q.blocked != 1 || q.completed+q.retried != 0 {
				t.Fatalf("worked=%t err=%v blocked=%d reason=%s", worked, err, q.blocked, q.reason)
			}
		})
	}
}

func TestMessageRelayLostLease(t *testing.T) {
	q := newMessageTestQueue(t)
	q.lost = true
	publish := messageTestPublisher(func(context.Context, string, eventbusbiz.Record) error { return nil })
	worked, err := relayNextMessage(t.Context(), q, publish)
	if !worked || !errors.Is(err, errMessageLeaseLost) || q.completed != 1 || q.retried+q.blocked != 0 {
		t.Fatalf("lost lease: worked=%t err=%v", worked, err)
	}
}

func TestMessageRelayFailureLog(t *testing.T) {
	logtest.PreserveDefault(t)
	var output bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	q := newMessageTestQueue(t)
	q.lease.Record.Payload = []byte("hidden-payload")
	q.lease.Record.Headers["ce_subject"] = "item/hidden-subject"
	q.lease.Digest = q.lease.Record.Digest()
	publish := messageTestPublisher(func(context.Context, string, eventbusbiz.Record) error {
		return errors.New("hidden-broker-text")
	})
	_, err := relayNextMessage(t.Context(), q, publish)
	logRelayFailure(t.Context(), err)
	got := output.String()
	if strings.Contains(got, "hidden-") || !strings.Contains(got, q.lease.EventID) ||
		!strings.Contains(got, `"worker":"event_message_relay"`) || !strings.Contains(got, `"stage":"publish"`) {
		t.Fatal("unexpected message relay diagnostics")
	}
}

func TestMessageRelayCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	q := newMessageTestQueue(t)
	publish := messageTestPublisher(func(context.Context, string, eventbusbiz.Record) error {
		cancel()
		return context.Canceled
	})
	if err := RunMessageRelay(ctx, q, publish); err != nil || q.claims != 1 || q.completed+q.retried+q.blocked != 0 {
		t.Fatalf("canceled publish: err=%v claims=%d", err, q.claims)
	}
	if err := RunMessageRelay(ctx, q, publish); err != nil || q.claims != 1 {
		t.Fatalf("canceled loop: err=%v claims=%d", err, q.claims)
	}
}

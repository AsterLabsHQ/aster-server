package eventbus

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

type relayTestQueue struct {
	lease       *Lease
	completed   int
	retried     int
	blocked     int
	completeErr error
}

func (queue *relayTestQueue) LeaseEventRelay(context.Context) (*Lease, error) {
	return queue.lease, nil
}

func (queue *relayTestQueue) CompleteEventRelay(context.Context, Lease) (bool, error) {
	queue.completed++
	return queue.completeErr == nil, queue.completeErr
}

func (queue *relayTestQueue) RetryEventRelay(context.Context, Lease) (bool, error) {
	queue.retried++
	return true, nil
}

func (queue *relayTestQueue) BlockEventRelay(context.Context, Lease) (bool, error) {
	queue.blocked++
	return true, nil
}

type relayTestPublisher func(context.Context, Event) error

func (publish relayTestPublisher) Publish(ctx context.Context, event Event) error {
	return publish(ctx, event)
}

func TestRelayBlocksInvalidMetadataWithoutPublishing(t *testing.T) {
	queue := &relayTestQueue{lease: &Lease{Event: Event{EventID: "invalid"}, Token: "first", Attempt: 1}}
	publish := relayTestPublisher(func(context.Context, Event) error {
		t.Fatal("invalid metadata reached the broker")
		return nil
	})
	worked, err := relayNext(t.Context(), queue, publish)
	if !worked || err == nil || queue.blocked != 1 || queue.completed != 0 || queue.retried != 0 {
		t.Fatalf("invalid metadata did not block the stream: %t, %v, %#v", worked, err, queue)
	}
}

func TestEventKeyEscapesLegacyScopeIdentity(t *testing.T) {
	event := Event{EventID: "legacy", TenantID: "旧/租户%", ScopeKind: SpaceScope, ScopeID: "space/old",
		Type: "space.config_published", SchemaVersion: 1, Sequence: 1, OccurredAt: time.Unix(1, 0)}
	if err := event.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := event.Key(); got != "%E6%97%A7%2F%E7%A7%9F%E6%88%B7%25/space/space%2Fold" {
		t.Fatalf("unexpected scope key: %q", got)
	}
}

func TestRelayRetriesBrokerFailureAndUncertainSettlement(t *testing.T) {
	event := Event{EventID: "event-1", TenantID: "tenant", ScopeKind: ProjectScope, ScopeID: "project",
		Type: "work_item.created", SchemaVersion: 1, Sequence: 1, OccurredAt: time.Now().UTC().Truncate(time.Microsecond)}
	queue := &relayTestQueue{lease: &Lease{Event: event, Token: "first", Attempt: 1}}
	brokerErr := errors.New("broker unavailable")
	settlementErr := errors.New("settlement interrupted")
	var received []Event
	var sendErr = brokerErr
	publish := relayTestPublisher(func(ctx context.Context, event Event) error {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > PublishTimeout {
			t.Fatal("relay publish has no bounded deadline")
		}
		received = append(received, event)
		return sendErr
	})
	attempt := func(wantErr error) {
		t.Helper()
		worked, err := relayNext(t.Context(), queue, publish)
		if !worked || !errors.Is(err, wantErr) {
			t.Fatalf("relay attempt = %t, %v; want true, %v", worked, err, wantErr)
		}
	}
	attempt(brokerErr)
	if queue.completed != 0 || queue.retried != 1 {
		t.Fatalf("unacknowledged publish completed or did not retry: %#v", queue)
	}
	queue.lease.Token, queue.lease.Attempt = "second", 2
	queue.completeErr, sendErr = settlementErr, nil
	attempt(settlementErr)
	queue.lease.Token, queue.lease.Attempt = "third", 3
	queue.completeErr = nil
	attempt(nil)
	if queue.completed != 2 || queue.retried != 1 || !reflect.DeepEqual(received, []Event{event, event, event}) {
		t.Fatalf("relay altered identity or mishandled settlement: %#v, %#v", queue, received)
	}
}

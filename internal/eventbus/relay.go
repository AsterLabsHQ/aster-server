package eventbus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// PublishTimeout must be shorter than the queue lease. The relay will retry
// with the same event identity if the publish outcome is uncertain.
const PublishTimeout = 8 * time.Second

type Lease struct {
	Event   Event
	Token   string
	Attempt int
}

type RelayQueue interface {
	LeaseEventRelay(context.Context) (*Lease, error)
	CompleteEventRelay(context.Context, Lease) (bool, error)
	RetryEventRelay(context.Context, Lease) (bool, error)
	BlockEventRelay(context.Context, Lease) (bool, error)
}

type Publisher interface {
	Publish(context.Context, Event) error
}

func RunRelay(ctx context.Context, queue RelayQueue, publisher Publisher) error {
	for ctx.Err() == nil {
		worked, err := relayNext(ctx, queue, publisher)
		if ctx.Err() != nil {
			break
		}
		if worked && err == nil {
			continue
		}
		delay := 250 * time.Millisecond
		if err != nil {
			logRelayFailure(ctx, err)
			delay = time.Second
		}
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
	}
	return nil
}

type relayFailure struct {
	stage string
	lease *Lease
	cause error
}

func (e relayFailure) Error() string { return e.cause.Error() }
func (e relayFailure) Unwrap() error { return e.cause }

func logRelayFailure(ctx context.Context, err error) {
	var failure relayFailure
	if !errors.As(err, &failure) {
		return
	}
	attrs := []slog.Attr{slog.String("event", "event.relay_failed"), slog.String("stage", failure.stage),
		slog.String("error_type", fmt.Sprintf("%T", failure.cause))}
	if failure.lease != nil {
		event := failure.lease.Event
		attrs = append(attrs, slog.String("event_id", event.EventID), slog.String("tenant_id", event.TenantID),
			slog.String("scope_kind", event.ScopeKind), slog.String("scope_id", event.ScopeID),
			slog.Int64("sequence", event.Sequence), slog.Int("attempt", failure.lease.Attempt))
	}
	slog.LogAttrs(ctx, slog.LevelWarn, "event relay attempt failed", attrs...)
}

func relayNext(ctx context.Context, queue RelayQueue, publisher Publisher) (bool, error) {
	claimCtx, cancelClaim := context.WithTimeout(ctx, PublishTimeout)
	lease, err := queue.LeaseEventRelay(claimCtx)
	cancelClaim()
	if err != nil {
		return false, relayFailure{stage: "claim", cause: err}
	}
	if lease == nil {
		return false, nil
	}
	if err := lease.Event.Validate(); err != nil {
		blockCtx, cancelBlock := context.WithTimeout(ctx, PublishTimeout)
		defer cancelBlock()
		_, blockErr := queue.BlockEventRelay(blockCtx, *lease)
		return true, relayFailure{stage: "invalid_metadata", cause: errors.Join(err, blockErr)}
	}
	publishCtx, cancelPublish := context.WithTimeout(ctx, PublishTimeout)
	err = publisher.Publish(publishCtx, lease.Event)
	cancelPublish()
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	finishCtx, cancelFinish := context.WithTimeout(ctx, PublishTimeout)
	defer cancelFinish()
	if err != nil {
		_, retryErr := queue.RetryEventRelay(finishCtx, *lease)
		if retryErr != nil {
			return true, relayFailure{stage: "schedule_retry", lease: lease, cause: errors.Join(err, retryErr)}
		}
		return true, relayFailure{stage: "publish", lease: lease, cause: err}
	}
	_, err = queue.CompleteEventRelay(finishCtx, *lease)
	if err != nil {
		return true, relayFailure{stage: "complete", lease: lease, cause: err}
	}
	return true, nil
}

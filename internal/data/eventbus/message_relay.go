package eventbus

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry/pglog"
)

const messageRelayWorker = "event_message_relay"

var errMessageLeaseLost = errors.New("message relay lease lost")

func RunMessageRelay(ctx context.Context, queue eventbusbiz.MessageRelayQueue, publisher eventbusbiz.MessagePublisher) error {
	for ctx.Err() == nil {
		worked, err := relayNextMessage(ctx, queue, publisher)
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

func relayNextMessage(ctx context.Context, queue eventbusbiz.MessageRelayQueue, publisher eventbusbiz.MessagePublisher) (worked bool, relayErr error) {
	start := time.Now()
	ctx, span := telemetry.StartWorkerSpan(ctx, messageRelayWorker)
	outcome := "idle"
	defer func() {
		// Broker errors can contain record data.
		var spanErr error
		if relayErr != nil {
			spanErr = errors.New(outcome)
		}
		telemetry.FinishWorkerSpan(span, outcome, spanErr)
		telemetry.RecordWorkerRun(ctx, messageRelayWorker, time.Since(start), outcome)
	}()

	claimCtx, cancelClaim := context.WithTimeout(ctx, eventbusbiz.PublishTimeout)
	lease, err := queue.LeaseMessageRelay(claimCtx)
	cancelClaim()
	if err != nil {
		outcome = "error"
		return false, relayFailure{stage: "claim", cause: err}
	}
	if lease == nil {
		return false, nil
	}
	span.SetAttributes(attribute.String("messaging.message.id", lease.EventID),
		attribute.String("messaging.destination.name", lease.Destination),
		attribute.Int("ones.relay.attempt", lease.Attempt))

	err = lease.Validate()
	if err == nil && ctx.Err() == nil {
		publishCtx, cancelPublish := relayPublishContext(ctx, span, lease.TraceParent, lease.TraceState)
		err = publisher.Publish(publishCtx, lease.Destination, lease.Record)
		cancelPublish()
	}
	if ctx.Err() != nil {
		outcome = "canceled"
		return true, ctx.Err()
	}

	finishCtx, cancelFinish := context.WithTimeout(ctx, eventbusbiz.PublishTimeout)
	defer cancelFinish()
	var settled bool
	var settleErr error
	var stage string
	reason := messageBlockReason(err)
	switch {
	case reason != "":
		outcome, stage = "blocked", reason
		settled, settleErr = queue.BlockMessageRelay(finishCtx, *lease, reason)
	case err != nil:
		outcome, stage = "retry", "publish"
		telemetry.RecordWorkerRetry(ctx, messageRelayWorker, "publish")
		settled, settleErr = queue.RetryMessageRelay(finishCtx, *lease)
		if settleErr != nil {
			stage = "schedule_retry"
		}
	default:
		outcome, stage = "ok", "complete"
		settled, settleErr = queue.CompleteMessageRelay(finishCtx, *lease)
		if settleErr != nil {
			telemetry.RecordWorkerRetry(ctx, messageRelayWorker, "complete")
		}
	}
	if settleErr != nil {
		outcome = "error"
		err = errors.Join(err, settleErr)
	} else if !settled {
		outcome, stage = "lost_lease", "lost_lease"
		err = errors.Join(err, errMessageLeaseLost)
	}
	if err != nil {
		return true, relayFailure{stage: stage, message: lease, cause: err}
	}
	return true, nil
}

func messageBlockReason(err error) string {
	for _, reason := range []error{eventbusbiz.ErrMessageMetadata, eventbusbiz.ErrMessageHeaders,
		eventbusbiz.ErrMessageKey, eventbusbiz.ErrMessagePayload} {
		if errors.Is(err, reason) {
			return reason.Error()
		}
	}
	return ""
}

type relayFailure struct {
	stage   string
	message *eventbusbiz.MessageLease
	cause   error
}

func (e relayFailure) Error() string { return e.cause.Error() }

func (e relayFailure) Unwrap() error { return e.cause }

func logRelayFailure(ctx context.Context, err error) {
	var failure relayFailure
	if !errors.As(err, &failure) {
		return
	}
	attrs := []slog.Attr{slog.String("event", "event.relay_failed"), slog.String("stage", failure.stage), slog.String("worker", messageRelayWorker)}
	attrs = append(attrs, telemetry.ErrorLogAttrs(failure.cause, pglog.Details)...)
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		attrs = append(attrs, slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	if m := failure.message; m != nil {
		attrs = append(attrs, slog.String("event_id", m.EventID), slog.String("tenant_id", m.TenantID),
			slog.String("source", m.Source), slog.String("destination", m.Destination),
			slog.Int64("sequence", m.StreamSequence), slog.Int("attempt", m.Attempt))
	}
	slog.LogAttrs(ctx, slog.LevelWarn, "message relay attempt failed", attrs...)
}

func relayPublishContext(ctx context.Context, span trace.Span, parent, state string) (context.Context, context.CancelFunc) {
	if parent != "" {
		carrier := propagation.MapCarrier{"traceparent": parent, "tracestate": state}
		ctx = propagation.TraceContext{}.Extract(ctx, carrier)
		if origin := trace.SpanContextFromContext(ctx); origin.IsRemote() {
			span.AddLink(trace.Link{SpanContext: origin})
		}
	}
	return context.WithTimeout(ctx, eventbusbiz.PublishTimeout)
}

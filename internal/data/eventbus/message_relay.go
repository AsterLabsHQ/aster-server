package eventbus

import (
	"context"
	"errors"
	"time"

	"go.opentelemetry.io/otel/attribute"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

const messageRelayWorker = "event_message_relay"

var errMessageLeaseLost = errors.New("message relay lease lost")

func RunMessageRelay(ctx context.Context, queue eventbusbiz.MessageRelayQueue, publisher eventbusbiz.MessagePublisher) error {
	return runRelay(ctx, func(ctx context.Context) (bool, error) {
		return relayNextMessage(ctx, queue, publisher)
	})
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
		return false, relayFailure{worker: messageRelayWorker, stage: "claim", cause: err}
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
		return true, relayFailure{worker: messageRelayWorker, stage: stage, message: lease, cause: err}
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

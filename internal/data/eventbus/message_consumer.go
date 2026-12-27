package eventbus

import (
	"context"
	"errors"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
)

// MessageProjection separates failed message attempts from infrastructure
// failures. Only the former have a durable retry budget.
type MessageProjection struct {
	eventbusbiz.MessageInbox
}

// Process returns a durable pause and the processing error, if any. Apply
// must finish rolling back before Fail opens its own transaction.
func (p MessageProjection) Process(ctx context.Context, record eventbusbiz.ReceivedMessage, release bool) (bool, error) {
	if release {
		err := p.Release(ctx, record)
		return err != nil, err
	}
	err := p.Apply(ctx, record)
	if err == nil || ctx.Err() != nil {
		return false, err
	}
	if reason, _ := eventbusbiz.MessageFailure(err); reason == "" {
		return errors.Is(err, eventbusbiz.ErrMessagePaused), err
	}
	paused, failure := p.Fail(ctx, record, err)
	if failure != nil {
		return false, errors.Join(err, failure)
	}
	return paused, err
}

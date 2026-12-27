package cli

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/internal/data/eventbus"
	"github.com/AsterLabsHQ/aster-server/internal/data/kafkaevents"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
)

func runMessageRelay(ctx context.Context, events *outbox.Service, config kafkaevents.Config) error {
	publisher, cleanup, err := wireMessagePublisher(ctx, config)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	defer cleanup()
	return eventbus.RunMessageRelay(ctx, events, publisher)
}

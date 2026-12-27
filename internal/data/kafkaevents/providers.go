package kafkaevents

import (
	"github.com/google/wire"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
)

var ProviderSet = wire.NewSet(
	NewMessagePublisher,
	wire.Bind(new(eventbusbiz.MessagePublisher), new(*MessagePublisher)),
)

package kafkaevents

import (
	"github.com/google/wire"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
)

// ProviderSet opens only the Kafka client requested by the selected command.
var ProviderSet = wire.NewSet(
	NewPublisher, NewConsumer,
	wire.Bind(new(eventbusbiz.Publisher), new(*Publisher)),
)

var MessageProviderSet = wire.NewSet(
	NewMessagePublisher,
	wire.Bind(new(eventbusbiz.MessagePublisher), new(*MessagePublisher)),
)

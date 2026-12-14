package data

import (
	"github.com/google/wire"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/data/kafkaevents"
)

// BrokerSet opens only the Kafka client requested by the selected command.
var BrokerSet = wire.NewSet(
	kafkaevents.NewPublisher, kafkaevents.NewConsumer,
	wire.Bind(new(eventbusbiz.Publisher), new(*kafkaevents.Publisher)),
)

func NewWebhookKey(cfg conf.Config) []byte { return cfg.Webhook.SigningKey.Bytes() }

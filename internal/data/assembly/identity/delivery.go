package identity

import (
	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/webhook"
)

// DeliverySet supplies webhook delivery independently of HTTP.
var DeliverySet = wire.NewSet(openplatform.NewService, webhook.NewClient)

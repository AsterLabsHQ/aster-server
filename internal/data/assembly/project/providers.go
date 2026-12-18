// Package project assembles the project service data providers.
package project

import (
	"github.com/google/wire"

	automationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/automation"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
)

// DeliverySet builds notification senders without the HTTP work-item pipeline.
var DeliverySet = wire.NewSet(NewChannelConfig, NewDeliveryChannels, notification.NewNotificationChannelSender)

var ProviderSet = wire.NewSet(
	NewAutomationRepo, NewChannelConfig, NewNotificationRepo,
	wire.Bind(new(automationbiz.Repo), new(*automation.Service)),
	wire.Bind(new(notificationbiz.Repo), new(*notification.Service)),
)

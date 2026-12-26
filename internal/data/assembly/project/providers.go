// Package project assembles the project service data providers.
package project

import (
	"github.com/google/wire"

	automationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/automation"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	"github.com/AsterLabsHQ/aster-server/internal/biz/workflow"
	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
)

// DeliverySet builds notification senders without the HTTP work-item pipeline.
var DeliverySet = wire.NewSet(NewChannelConfig, NewDeliveryChannels, notification.NewNotificationChannelSender, NewNotificationMailSender)

var repositories = wire.NewSet(
	NewDefinitionRepo, NewProjectMemberCleanup, NewAutomationRepo, NewChannelConfig, NewNotificationRepo,
	notification.NewDueReminders,
	wire.Bind(new(definitionbiz.Repo), new(*definition.Service)),
	wire.Bind(new(workflow.Definition), new(*definition.Service)),
	wire.Bind(new(automationbiz.Repo), new(*automation.Service)),
	wire.Bind(new(notificationbiz.Repo), new(*notification.Service)),
	wire.Bind(new(workflow.Reminders), new(*notification.DueReminders)),
)

var HTTPSet = wire.NewSet(repositories, wire.Value(AutomationHTTP))

var ProviderSet = wire.NewSet(repositories, wire.Value(AutomationExecution))

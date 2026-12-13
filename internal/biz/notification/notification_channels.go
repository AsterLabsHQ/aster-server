package notification

import (
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

type (
	NotificationChannel            = notificationmodel.NotificationChannel
	NotificationChannelChoice      = notificationmodel.NotificationChannelChoice
	NotificationChannelResult      = notificationmodel.NotificationChannelResult
	CreateNotificationChannelInput = notificationmodel.CreateNotificationChannelInput
	UpdateNotificationChannelInput = notificationmodel.UpdateNotificationChannelInput
)

func ValidNotificationChannelID(value string) bool {
	return platformid.IsValidUUIDv7(value)
}

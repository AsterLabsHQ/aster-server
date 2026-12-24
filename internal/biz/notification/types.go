package notification

import notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"

const MaxMutedNotificationProjects = notificationmodel.MaxMutedNotificationProjects

type NotificationContent = notificationmodel.Content

type NotificationWorkItem = notificationmodel.NotificationWorkItem

type NotificationStatusChange = notificationmodel.NotificationStatusChange

type NotificationImportResult = notificationmodel.NotificationImportResult

type NotificationNode = notificationmodel.NotificationNode

type NotificationDue = notificationmodel.NotificationDue

type NotificationCategories = notificationmodel.NotificationCategories

type MemberNotificationPreferences = notificationmodel.MemberNotificationPreferences

type UpdateMemberNotificationPreferencesInput = notificationmodel.UpdateMemberNotificationPreferencesInput

func DefaultNotificationCategories() NotificationCategories {
	return notificationmodel.DefaultNotificationCategories()
}

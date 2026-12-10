package store

import (
	"encoding/json"

	"ones.local/backend/internal/notificationkit"
)

// NotificationTemplate keeps authored text and referenced fields separate.
// Delivery channels share this shape and apply their own visibility policy.
type NotificationTemplate = notificationkit.NotificationTemplate
type NotificationTemplateField = notificationkit.NotificationTemplateField

type NotificationContent = notificationkit.Content

type NotificationContentField = notificationkit.NotificationContentField
type NotificationLink = notificationkit.NotificationLink

func notificationFieldText(value json.RawMessage) string { return notificationkit.FieldText(value) }

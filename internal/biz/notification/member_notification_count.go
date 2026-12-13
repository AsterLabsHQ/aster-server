package notification

import notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"

// ValidMemberNotificationKind reports whether the inbox can filter on a kind.
func ValidMemberNotificationKind(kind string) bool {
	return notificationmodel.ValidMemberNotificationKind(kind)
}

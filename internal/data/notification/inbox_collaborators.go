package notification

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

type (
	MemberNotificationActor = notificationmodel.MemberNotificationActor
	MemberNotificationRule  = notificationmodel.MemberNotificationRule
	NotificationAction      = notificationmodel.NotificationAction
)

const (
	memberNotificationReadPermission = "member_notification.read"
	memberNotificationAckPermission  = "member_notification.acknowledge"
	preferencesReadPermission        = "member_notification_preferences.read"
	preferencesUpdatePermission      = "member_notification_preferences.update"
	metricDigestNotificationKind     = "metric_digest"
	notificationMaskedValue          = "***"
)

type InboxCollaborators struct {
	Authorize          func(context.Context, *sql.Tx, authz.Subject, string) (authz.Context[sql.Tx], error)
	ProjectFields      func(context.Context, *sql.Tx, authz.Subject, []notificationmodel.FieldProjection, map[string]map[string]bool) (map[string]map[string]map[string]string, error)
	NodeLinkVisible    func(context.Context, *sql.Tx, authz.Subject, string, string, string, json.RawMessage) (bool, error)
	RecycleLinkVisible func(context.Context, *sql.Tx, authz.Subject, string, string, string) (bool, error)
	MintActions        func(context.Context, *sql.Tx, authz.Subject, []notificationmodel.NodeActionCandidate, time.Time) (map[string][]NotificationAction, error)
	RenderMetricDigest func(context.Context, *sql.Tx, authz.Subject, string, []byte, time.Time, string) (notificationbiz.NotificationContent, error)
}

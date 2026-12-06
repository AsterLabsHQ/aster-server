package notification

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/notificationkit"
)

type (
	MemberNotification      = notificationkit.MemberNotification
	MemberNotificationQuery = notificationkit.MemberNotificationQuery
	MemberNotificationPage  = notificationkit.MemberNotificationPage
	MemberNotificationActor = notificationkit.MemberNotificationActor
	MemberNotificationRule  = notificationkit.MemberNotificationRule
	NotificationAction      = notificationkit.NotificationAction
)

const (
	memberNotificationReadPermission = "member_notification.read"
	memberNotificationAckPermission  = "member_notification.acknowledge"
	metricDigestNotificationKind     = "metric_digest"
	notificationMaskedValue          = "***"
)

type InboxCollaborators struct {
	Authorize          func(context.Context, *sql.Tx, authz.Subject, string) (authz.Context, error)
	ProjectFields      func(context.Context, *sql.Tx, authz.Subject, []notificationkit.FieldProjection, map[string]map[string]bool) (map[string]map[string]map[string]string, error)
	NodeLinkVisible    func(context.Context, *sql.Tx, authz.Subject, string, string, string, json.RawMessage) (bool, error)
	RecycleLinkVisible func(context.Context, *sql.Tx, authz.Subject, string, string, string) (bool, error)
	MintActions        func(context.Context, *sql.Tx, authz.Subject, []notificationkit.NodeActionCandidate, time.Time) (map[string][]NotificationAction, error)
	RenderMetricDigest func(context.Context, *sql.Tx, authz.Subject, string, []byte, time.Time, string) (NotificationContent, error)
}

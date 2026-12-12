package notification

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"ones.local/backend/internal/contracts/notificationcontract"
	"ones.local/backend/internal/kernel/authz"
)

type (
	MemberNotification      = notificationcontract.MemberNotification
	MemberNotificationQuery = notificationcontract.MemberNotificationQuery
	MemberNotificationPage  = notificationcontract.MemberNotificationPage
	MemberNotificationActor = notificationcontract.MemberNotificationActor
	MemberNotificationRule  = notificationcontract.MemberNotificationRule
	NotificationAction      = notificationcontract.NotificationAction
)

const (
	memberNotificationReadPermission = "member_notification.read"
	memberNotificationAckPermission  = "member_notification.acknowledge"
	metricDigestNotificationKind     = "metric_digest"
	notificationMaskedValue          = "***"
)

type InboxCollaborators struct {
	Authorize          func(context.Context, *sql.Tx, authz.Subject, string) (authz.Context, error)
	ProjectFields      func(context.Context, *sql.Tx, authz.Subject, []notificationcontract.FieldProjection, map[string]map[string]bool) (map[string]map[string]map[string]string, error)
	NodeLinkVisible    func(context.Context, *sql.Tx, authz.Subject, string, string, string, json.RawMessage) (bool, error)
	RecycleLinkVisible func(context.Context, *sql.Tx, authz.Subject, string, string, string) (bool, error)
	MintActions        func(context.Context, *sql.Tx, authz.Subject, []notificationcontract.NodeActionCandidate, time.Time) (map[string][]NotificationAction, error)
	RenderMetricDigest func(context.Context, *sql.Tx, authz.Subject, string, []byte, time.Time, string) (NotificationContent, error)
}

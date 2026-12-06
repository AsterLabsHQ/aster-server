package notification

import (
	"context"
	"database/sql"
	"encoding/json"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/notificationkit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/webhook"
)

type (
	NotificationContent      = notificationkit.Content
	NotificationContentField = notificationkit.NotificationContentField
	NotificationLink         = notificationkit.NotificationLink
	MetricDigestContent      = notificationkit.MetricDigestContent
	MetricDigestChart        = notificationkit.MetricDigestChart
	MetricDigestRequest      = notificationkit.MetricDigestRequest
	ChannelDelivery          = notificationkit.ChannelDelivery
)

// ChannelCollaborators supply authority and data owned by legacy packages.
// Each receives the domain's current transaction so checks and writes share locks.
type ChannelCollaborators struct {
	Inbox                InboxCollaborators
	AuthorizeSpace       func(context.Context, *sql.Tx, authz.Subject, string, bool) (authz.Context, error)
	AuthorizeProject     func(context.Context, *sql.Tx, authz.Subject, string) (authz.Context, error)
	AppendAudit          func(context.Context, *sql.Tx, authz.Subject, string, NotificationChannel, string, bool) error
	CheckAutomationGrant func(context.Context, *sql.Tx, string, string, string, int64) error
	LoadMetricDigest     func(context.Context, *sql.Tx, MetricDigestRequest) (func(string) (NotificationContent, error), error)
	ReadPublicFormulas   func(context.Context, *sql.Tx, string, string, string, string, []string) (map[string]json.RawMessage, error)
}

type Service struct {
	tx            *platformdb.TxManager
	channels      ChannelConfig
	collaborators ChannelCollaborators
}

func NewService(tx *platformdb.TxManager, config ChannelConfig, collaborators ChannelCollaborators) *Service {
	if config.validatePublicEndpoint == nil {
		config.validatePublicEndpoint = webhook.ValidatePublicEndpoint
	}
	return &Service{tx: tx, channels: config, collaborators: collaborators}
}

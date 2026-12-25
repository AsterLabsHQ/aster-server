package notification

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/clock"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/webhook"
)

type (
	NotificationContentField = notificationmodel.NotificationContentField
	NotificationLink         = notificationmodel.NotificationLink
	MetricDigestContent      = notificationmodel.MetricDigestContent
	MetricDigestChart        = notificationmodel.MetricDigestChart
	MetricDigestRequest      = notificationtx.MetricDigestRequest
	ChannelDelivery          = notificationmodel.ChannelDelivery
)

// ChannelCollaborators supply authority and data owned by legacy packages.
// Each receives the domain's current transaction so checks and writes share locks.
type ChannelCollaborators struct {
	Inbox                InboxCollaborators
	AuthorizeSpace       func(context.Context, *sql.Tx, authz.Subject, string, bool) (authz.Context[sql.Tx], error)
	AuthorizeProject     func(context.Context, *sql.Tx, authz.Subject, string) (authz.Context[sql.Tx], error)
	AppendAudit          func(context.Context, *sql.Tx, authz.Subject, string, notificationbiz.NotificationChannel, string, bool) error
	CheckAutomationGrant func(context.Context, *sql.Tx, string, string, string, int64) error
	LoadMetricDigest     func(context.Context, *sql.Tx, MetricDigestRequest) (func(string) (notificationbiz.NotificationContent, error), error)
	ReadPublicFormulas   func(context.Context, *sql.Tx, string, string, string, string, []string) (map[string]json.RawMessage, error)
}

type Service struct {
	tx            *platformdb.TxManager
	channels      ChannelConfig
	collaborators ChannelCollaborators
	clock         clock.Clock
}

func NewService(tx *platformdb.TxManager, config ChannelConfig, collaborators ChannelCollaborators) *Service {
	if config.validatePublicEndpoint == nil {
		config.validatePublicEndpoint = webhook.ValidatePublicEndpoint
	}
	return &Service{tx: tx, channels: config, collaborators: collaborators, clock: clock.System()}
}

func (s *Service) now() time.Time {
	return clock.Default(s.clock).Now()
}

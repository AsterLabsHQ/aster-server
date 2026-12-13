// Package openplatformfixture connects integration tests to the production
// OpenPlatform domain without giving legacy packages a production dependency.
package openplatformfixture

import (
	"database/sql"

	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
)

type (
	Service                           = openplatform.Service
	ApplicationAccessToken            = openplatformbiz.ApplicationAccessToken
	ApplicationInstallationCredential = openplatformbiz.ApplicationInstallationCredential
	CreateApplicationInput            = openplatformbiz.CreateApplicationInput
	InstallApplicationInput           = openplatformbiz.InstallApplicationInput
	EventActor                        = openplatformbiz.EventActor
	EventFeedQuery                    = openplatformbiz.EventFeedQuery
	EventFeedPage                     = openplatformbiz.EventFeedPage
	EventSubscription                 = openplatformbiz.EventSubscription
	CreateEventSubscriptionInput      = openplatformbiz.CreateEventSubscriptionInput
	WebhookDelivery                   = openplatformbiz.WebhookDelivery
	WebhookDeliveryQuery              = openplatformbiz.WebhookDeliveryQuery
	WebhookDeliveryResult             = webhook.DeliveryResult
	WebhookJob                        = openplatform.WebhookJob
)

const (
	ApplicationScopeEventsManage = openplatformbiz.ApplicationScopeEventsManage
	ApplicationTokenPrefix       = openplatformbiz.ApplicationTokenPrefix
)

func New(conn *sql.DB) *Service {
	return openplatform.NewService(platformdb.NewTxManager(conn))
}

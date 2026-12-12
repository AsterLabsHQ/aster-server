// Package openplatformfixture connects integration tests to the production
// OpenPlatform domain without giving legacy packages a production dependency.
package openplatformfixture

import (
	"database/sql"

	"ones.local/backend/internal/domain/openplatform"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/webhook"
)

type (
	Service                           = openplatform.Service
	ApplicationAccessToken            = openplatform.ApplicationAccessToken
	ApplicationInstallationCredential = openplatform.ApplicationInstallationCredential
	CreateApplicationInput            = openplatform.CreateApplicationInput
	InstallApplicationInput           = openplatform.InstallApplicationInput
	EventActor                        = openplatform.EventActor
	EventFeedQuery                    = openplatform.EventFeedQuery
	EventFeedPage                     = openplatform.EventFeedPage
	EventSubscription                 = openplatform.EventSubscription
	CreateEventSubscriptionInput      = openplatform.CreateEventSubscriptionInput
	WebhookDelivery                   = openplatform.WebhookDelivery
	WebhookDeliveryQuery              = openplatform.WebhookDeliveryQuery
	WebhookDeliveryResult             = webhook.DeliveryResult
	WebhookJob                        = openplatform.WebhookJob
)

const (
	ApplicationScopeEventsManage = openplatform.ApplicationScopeEventsManage
	ApplicationTokenPrefix       = openplatform.ApplicationTokenPrefix
)

func New(conn *sql.DB) *Service {
	return openplatform.NewService(platformdb.NewTxManager(conn))
}

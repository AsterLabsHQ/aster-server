package identity

import (
	"context"

	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/webhook"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

// DeliverySet provides the webhook client and combines both delivery queues.
var DeliverySet = wire.NewSet(openplatform.NewService, webhook.NewClient, NewDeliveryQueues)

// NewDeliveryQueues constructs the senders without starting any polling.
func NewDeliveryQueues(platform *openplatform.Service, webhooks *webhook.Client, key []byte, channels *notification.Service, sender notification.NotificationChannelSender) ([]jobrunner.Queue, error) {
	if len(key) == 0 {
		return nil, &conf.ValidationError{Role: conf.RoleDeliverEvents, Issues: []conf.Issue{{
			EnvVar: "ONES_WEBHOOK_SIGNING_KEY", Message: "ONES_WEBHOOK_SIGNING_KEY is required to deliver events",
		}}}
	}
	return []jobrunner.Queue{
		{Name: string(jobs.WebhookDeliveryQueue), Parallelism: 4, Run: func(ctx context.Context) (bool, error) {
			return platform.DeliverNextWebhook(ctx, webhooks, key)
		}},
		{Name: string(jobs.NotificationChannelDeliveryQueue), Parallelism: 4, Run: func(ctx context.Context) (bool, error) {
			return channels.RunNextNotificationChannelDelivery(ctx, sender)
		}},
	}, nil
}

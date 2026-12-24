package cli

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/webhook"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

// NewIdentityMailService supplies the sealed-message store for deliver-events.
func NewIdentityMailService(cfg conf.Config, tx *platformdb.TxManager) (*identity.Service, error) {
	secrets, err := identity.NewSecrets(cfg.SingleSignOn.Key.Bytes())
	if err != nil {
		return nil, err
	}
	return identity.NewService(tx, identity.WithSecrets(secrets)), nil
}

// NewIdentityMailSender returns nil when SMTP is unconfigured so the queue stays idle.
func NewIdentityMailSender(cfg conf.Config) (identity.MailSender, error) {
	if !cfg.Mail.Configured() {
		return nil, nil
	}
	return identity.NewSMTPMailer(cfg.Mail)
}

// NewDeliveryQueues constructs the senders without starting any polling.
func NewDeliveryQueues(
	platform *openplatform.Service,
	webhooks *webhook.Client,
	key []byte,
	channels *notification.Service,
	sender notification.NotificationChannelSender,
	identities *identity.Service,
	mail identity.MailSender,
) ([]jobrunner.Queue, error) {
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
		{Name: "identity_mail", Parallelism: 4, Run: func(ctx context.Context) (bool, error) {
			return identities.DeliverNextIdentityMail(ctx, mail)
		}},
	}, nil
}

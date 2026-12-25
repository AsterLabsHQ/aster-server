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
	"github.com/AsterLabsHQ/aster-server/pkg/smtpmail"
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

// NewNotificationMailSender returns nil when SMTP is unconfigured so the notification mail job is not started.
func NewNotificationMailSender(cfg conf.Config) (notification.MailSender, error) {
	if !cfg.Mail.Configured() {
		return nil, nil
	}
	return smtpmail.NewClient(smtpmail.Config{
		SMTPAddr:     cfg.Mail.SMTPAddr,
		SMTPUser:     cfg.Mail.SMTPUser,
		SMTPPassword: cfg.Mail.SMTPPassword.Value(),
		From:         cfg.Mail.From,
	})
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
	notificationMail notification.MailSender,
) ([]jobrunner.Queue, error) {
	if len(key) == 0 {
		return nil, &conf.ValidationError{Role: conf.RoleDeliverEvents, Issues: []conf.Issue{{
			EnvVar: "ONES_WEBHOOK_SIGNING_KEY", Message: "ONES_WEBHOOK_SIGNING_KEY is required to deliver events",
		}}}
	}
	queues := []jobrunner.Queue{
		{Name: string(jobs.WebhookDeliveryQueue), Parallelism: 4, Run: func(ctx context.Context) (bool, error) {
			return platform.DeliverNextWebhook(ctx, webhooks, key)
		}},
		{Name: string(jobs.NotificationChannelDeliveryQueue), Parallelism: 4, Run: func(ctx context.Context) (bool, error) {
			return channels.RunNextNotificationChannelDelivery(ctx, sender)
		}},
		{Name: "identity_mail", Parallelism: 4, Run: func(ctx context.Context) (bool, error) {
			return identities.DeliverNextIdentityMail(ctx, mail)
		}},
	}
	if notificationMail != nil {
		queues = append(queues, jobrunner.Queue{Name: "notification_mail", Parallelism: 4, Run: func(ctx context.Context) (bool, error) {
			return channels.DeliverNextNotificationMail(ctx, notificationMail)
		}})
	}
	return queues, nil
}

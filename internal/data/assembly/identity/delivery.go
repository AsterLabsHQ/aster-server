package identity

import (
	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/identity/membership"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/webhook"
	"github.com/AsterLabsHQ/aster-server/pkg/smtpmail"
)

// Delivery needs the identity key but no sign-in client.
var DeliverySet = wire.NewSet(
	openplatform.NewService, webhook.NewClient, membership.NewSecrets,
	NewIdentityMailService, NewSMTPClient, NewIdentityMailSender,
)

func NewIdentityMailService(tx *platformdb.TxManager, secrets *identity.Secrets) *identity.Service {
	return identity.NewService(tx, identity.WithSecrets(secrets))
}

// Both mail queues use the same transport and sender address.
func NewSMTPClient(cfg conf.Config) (*smtpmail.Client, error) {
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

func NewIdentityMailSender(client *smtpmail.Client) identity.MailSender {
	if client == nil {
		return nil
	}
	return identity.NewSMTPMailer(client)
}

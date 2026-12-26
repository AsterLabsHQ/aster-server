package openplatform

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

// Repo defines the open platform operations.
type Repo interface {
	Applications(context.Context, authz.Subject) ([]Application, error)
	CreateApplication(context.Context, authz.Subject, string, CreateApplicationInput) (Application, error)
	ApplicationInstallations(context.Context, authz.Subject) ([]ApplicationInstallation, error)
	InstallApplication(context.Context, authz.Subject, string, InstallApplicationInput) (ApplicationInstallationCredential, error)
	RotateApplicationSecret(context.Context, authz.Subject, string, string) (ApplicationInstallationCredential, error)
	UninstallApplication(context.Context, authz.Subject, string, string) error
	ApplicationProjectGrants(context.Context, authz.Subject, string) ([]ApplicationProjectGrant, error)
	PutApplicationProjectGrant(context.Context, authz.Subject, string, string, string, SetApplicationProjectGrantInput) (ApplicationProjectGrant, error)
	RemoveApplicationProjectGrant(context.Context, authz.Subject, string, string, string) error
	ApplicationIdentity(context.Context, authz.InstallationBearer) (ApplicationIdentity, error)
	IssueApplicationToken(context.Context, string, string, string, []string) (ApplicationAccessToken, error)
	ResolveApplicationToken(context.Context, string) (authz.InstallationBearer, error)
	EventSubscriptions(context.Context, EventActor, string) ([]EventSubscription, error)
	CreateEventSubscription(context.Context, EventActor, CreateEventSubscriptionInput) (EventSubscription, error)
	DeleteEventSubscription(context.Context, EventActor, string) error
	EventSubscriptionEvents(context.Context, EventActor, string, EventFeedQuery) (EventFeedPage, error)
	EventSubscriptionCheckpoint(context.Context, EventActor, string) (EventCheckpoint, error)
	PrepareWebhookVerification(context.Context, EventActor, string) (WebhookVerification, error)
	ActivateVerifiedWebhook(context.Context, EventActor, WebhookVerification) (EventSubscription, error)
	WebhookDeliveries(context.Context, EventActor, string, WebhookDeliveryQuery) (WebhookDeliveryPage, error)
	ReplayWebhookDelivery(context.Context, EventActor, string, string) (WebhookDelivery, error)
}

// WebhookVerifier checks that a subscription endpoint answers its verification challenge.
type WebhookVerifier interface {
	Verify(context.Context, string, []byte) error
}

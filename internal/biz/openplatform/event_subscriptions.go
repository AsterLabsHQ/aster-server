package openplatform

import (
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
)

// EventActor carries the authenticated subject and, for an installation, the
// bearer proof checked again against live state inside the command transaction.
type EventActor struct {
	Subject authz.Subject
	Bearer  authz.InstallationBearer
}

type (
	EventType         = eventmodel.EventType
	SubscriptionEvent = eventmodel.SubscriptionEvent
)

func EventCatalog() []EventType { return eventmodel.EventCatalog() }

type EventSubscription struct {
	ID             string     `json:"id"`
	InstallationID string     `json:"installationId"`
	ProjectID      string     `json:"projectId"`
	EventTypes     []string   `json:"eventTypes"`
	EndpointURL    string     `json:"endpointUrl,omitempty"`
	Status         string     `json:"status"`
	CreatedAt      time.Time  `json:"createdAt"`
	ActivatedAt    *time.Time `json:"activatedAt,omitempty"`
	RevokedAt      *time.Time `json:"revokedAt,omitempty"`
	StartCursor    string     `json:"startCursor,omitempty"`
}

type CreateEventSubscriptionInput struct {
	InstallationID string   `json:"installationId"`
	ProjectID      string   `json:"projectId"`
	EventTypes     []string `json:"eventTypes"`
	EndpointURL    string   `json:"endpointUrl,omitempty"`
	SigningSeed    []byte   `json:"-"`
}

type WebhookVerification struct {
	SubscriptionID  string `json:"-"`
	EndpointURL     string `json:"-"`
	SigningSeed     []byte `json:"-"`
	TenantID        string `json:"-"`
	AuthorizationID int64  `json:"-"`
}

package openplatform

import "time"

type WebhookDelivery struct {
	ID             string     `json:"id"`
	EventID        string     `json:"eventId"`
	EventType      string     `json:"eventType"`
	Status         string     `json:"status"`
	AttemptCount   int        `json:"attemptCount"`
	CreatedAt      time.Time  `json:"createdAt"`
	OccurredAt     time.Time  `json:"occurredAt"`
	NextAttemptAt  *time.Time `json:"nextAttemptAt,omitempty"`
	LastAttemptAt  *time.Time `json:"lastAttemptAt,omitempty"`
	FinishedAt     *time.Time `json:"finishedAt,omitempty"`
	LastStatusCode int        `json:"lastStatusCode,omitempty"`
	FailureReason  string     `json:"failureReason,omitempty"`
}

type WebhookDeliveryQuery struct {
	Limit  int
	Cursor string
}

type WebhookDeliveryPage struct {
	Items      []WebhookDelivery `json:"items"`
	NextCursor string            `json:"nextCursor,omitempty"`
}

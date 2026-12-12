package notificationcontract

import "time"

type NotificationChannelDeliveryReceipt struct {
	ID             string     `json:"id"`
	ChannelID      string     `json:"channelId"`
	ChannelKind    string     `json:"channelKind"`
	Status         string     `json:"status"`
	AttemptCount   int        `json:"attemptCount"`
	LastStatusCode int        `json:"lastStatusCode,omitempty"`
	FailureReason  string     `json:"failureReason,omitempty"`
	CreatedAt      time.Time  `json:"createdAt"`
	LastAttemptAt  *time.Time `json:"lastAttemptAt,omitempty"`
	NextAttemptAt  *time.Time `json:"nextAttemptAt,omitempty"`
	FinishedAt     *time.Time `json:"finishedAt,omitempty"`
}

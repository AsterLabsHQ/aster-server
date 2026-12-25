package identity

import "time"

type SignInAttempt struct {
	State        string
	BrowserToken string
	ExpiresAt    time.Time
}

type SignInTicketInput struct {
	State        string `json:"state"`
	ChallengeID  string `json:"challengeId,omitempty"`
	Code         string `json:"code,omitempty"`
	BrowserToken string `json:"-"`
}

package identity

import "time"

type SignInAttempt struct {
	State        string
	BrowserToken string
	ExpiresAt    time.Time
}

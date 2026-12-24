package identity

import "time"

type AccountSession struct {
	Method          string    `json:"-"`
	UserID          string    `json:"userId"`
	Name            string    `json:"name"`
	Login           string    `json:"login,omitempty"`
	ExpiresAt       time.Time `json:"expiresAt"`
	RenewableUntil  time.Time `json:"renewableUntil"`
	AuthenticatedAt time.Time `json:"-"`
}

type AccountSessionCredential struct {
	AccountSession
	Token string `json:"-"`
}

type AccountOrganization struct {
	TenantID string `json:"-"`
	Slug     string `json:"slug"`
	Name     string `json:"name"`
}

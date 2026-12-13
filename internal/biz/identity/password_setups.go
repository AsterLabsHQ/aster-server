package identity

import "time"

type PasswordSetup struct {
	TenantID  string    `json:"-"`
	MemberID  string    `json:"memberId"`
	Login     string    `json:"login"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type PasswordSetupInvitation struct {
	TenantName string    `json:"tenantName"`
	MemberName string    `json:"memberName"`
	Login      string    `json:"login"`
	ExpiresAt  time.Time `json:"expiresAt"`
}

type AccountPasswordSetupInvitation struct {
	Name      string    `json:"name"`
	Login     string    `json:"login"`
	ExpiresAt time.Time `json:"expiresAt"`
}

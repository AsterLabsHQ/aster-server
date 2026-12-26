package identity

import "time"

const MemberSessionTokenPrefix = "ones_member_"

type MemberSession struct {
	TenantID    string `json:"tenantId"`
	MemberID    string `json:"memberId"`
	Name        string `json:"name"`
	Login       string `json:"login,omitempty"`
	TenantAdmin bool   `json:"tenantAdmin"`
	// Personal accounts change their password in the account center.
	CanChangePassword bool      `json:"canChangePassword"`
	ExpiresAt         time.Time `json:"expiresAt"`
	RenewableUntil    time.Time `json:"renewableUntil"`
	UserID            string    `json:"-"`
	AuthenticatedAt   time.Time `json:"-"`
}

// ActiveMemberSession is one place where a member is signed in to an organization.
type ActiveMemberSession struct {
	ID         string    `json:"id"`
	Method     string    `json:"method"`
	SignedInAt time.Time `json:"signedInAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
	Current    bool      `json:"current"`
}

type MemberSessionCredential struct {
	MemberSession
	Token string `json:"-"`
}

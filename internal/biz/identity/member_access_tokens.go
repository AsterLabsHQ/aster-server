package identity

import "time"

const MemberAccessTokenPrefix = "ones_pat_"

// MemberAccessToken lets a member act without a browser session. Revoked
// rows remain available to show who issued each credential.
type MemberAccessToken struct {
	ID         string     `json:"id"`
	MemberID   string     `json:"memberId"`
	Name       string     `json:"name"`
	IssuedBy   string     `json:"issuedBy"`
	CreatedAt  time.Time  `json:"createdAt"`
	ExpiresAt  *time.Time `json:"expiresAt"`
	LastUsedAt *time.Time `json:"lastUsedAt"`
	RevokedAt  *time.Time `json:"revokedAt"`
}

// IssuedMemberAccessToken carries the secret, which is shown once and never stored.
type IssuedMemberAccessToken struct {
	MemberAccessToken
	Token string `json:"token"`
}

type IssueMemberAccessTokenInput struct {
	Name string `json:"name"`
	// ExpiresInDays is nil for a token that stays valid until revoked.
	ExpiresInDays *int `json:"expiresInDays"`
}

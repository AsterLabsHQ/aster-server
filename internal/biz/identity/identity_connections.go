package identity

import "time"

const (
	JoinInviteOnly = "invite_only"
	JoinSSO        = "sso"
)

// IdentityConnection is the sign-in service of an organization. Its secret can
// be written, but never read.
type IdentityConnection struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Issuer    string `json:"issuer"`
	ClientID  string `json:"clientId"`
	HasSecret bool   `json:"hasSecret"`
	Status    string `json:"status"`
	Tested    bool   `json:"tested"`
	// LastFailure tells owners why the latest sign-in did not work.
	LastFailure string    `json:"lastFailure,omitempty"`
	Revision    int64     `json:"revision"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// IdentityConnectionInput replaces the configuration. A missing secret keeps
// the present one.
type IdentityConnectionInput struct {
	Name             string  `json:"name"`
	Issuer           string  `json:"issuer"`
	ClientID         string  `json:"clientId"`
	ClientSecret     *string `json:"clientSecret"`
	ExpectedRevision int64   `json:"expectedRevision"`
}

// SignInPolicy says how members enter an organization. Owners can always use
// their password, so that a broken service cannot lock everybody out.
type SignInPolicy struct {
	PasswordEnabled bool   `json:"passwordEnabled"`
	JoinMode        string `json:"joinMode"`
	SessionHours    int    `json:"sessionHours"`
	Revision        int64  `json:"revision"`
}

type SignInPolicyInput struct {
	PasswordEnabled  bool   `json:"passwordEnabled"`
	JoinMode         string `json:"joinMode"`
	SessionHours     int    `json:"sessionHours"`
	ExpectedRevision int64  `json:"expectedRevision"`
}

type SignInConnection struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type SignInMethods struct {
	Password    bool               `json:"password"`
	TenantName  string             `json:"tenantName"`
	Connections []SignInConnection `json:"connections"`
}

// IdentityLink is a connection that the member can sign in with.
type IdentityLink struct {
	ConnectionID   string    `json:"connectionId"`
	ConnectionName string    `json:"connectionName"`
	LinkedAt       time.Time `json:"linkedAt"`
}

// ConnectionStart sends a browser to a sign-in service.
type ConnectionStart struct {
	URL          string
	BrowserToken string
	ExpiresAt    time.Time
}

// ConnectionReturn is what the sign-in service sent back through the browser.
type ConnectionReturn struct {
	State        string
	Code         string
	Error        string
	BrowserToken string
}

// ConnectionOutcome has a session only for a sign-in.
type ConnectionOutcome struct {
	Purpose string
	Session *MemberSessionCredential
}

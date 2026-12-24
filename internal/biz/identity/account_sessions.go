package identity

import "time"

const (
	OrganizationCreationAnyAccount    = "any_account"
	OrganizationCreationPlatformAdmin = "platform_admin"

	SignInMethodPassword = "password"
	SignInMethodCode     = "code"
	SignInMethodSSO      = "sso"
)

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

type PlatformSettings struct {
	RegistrationOpen     bool     `json:"registrationOpen"`
	OrganizationCreation string   `json:"organizationCreation"`
	AllowedMethods       []string `json:"allowedMethods"`
	Revision             int64    `json:"revision"`
}

type AccountSignInOptions struct {
	Password     bool `json:"password"`
	Code         bool `json:"code"`
	Registration bool `json:"registration"`
}

type CreateAccountOrganizationInput struct {
	Name string `json:"name"`
	Slug string `json:"slug"`
}

type CreatedAccountOrganization struct {
	TenantID string `json:"tenantId"`
	MemberID string `json:"memberId"`
	Slug     string `json:"slug"`
}

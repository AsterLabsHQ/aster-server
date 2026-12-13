package openplatform

const (
	ApplicationTokenPrefix  = "ones_app_"
	ApplicationSecretPrefix = "ones_secret_"
	ApplicationTokenTTL     = 900
)

type ApplicationAccessToken struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int    `json:"expires_in"`
	Scope       string `json:"scope"`
}

type ApplicationIdentity struct {
	Kind           string   `json:"kind"`
	ApplicationID  string   `json:"applicationId"`
	InstallationID string   `json:"installationId"`
	TenantID       string   `json:"tenantId"`
	Name           string   `json:"name"`
	Scopes         []string `json:"scopes"`
}

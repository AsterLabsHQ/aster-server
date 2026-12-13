package openplatform

import "time"

const (
	ApplicationScopeProjectsRead   = "projects:read"
	ApplicationScopeWorkItemsRead  = "work_items:read"
	ApplicationScopeWorkItemsWrite = "work_items:write"
	ApplicationScopeEventsRead     = "events:read"
	ApplicationScopeEventsManage   = "events:manage"
)

type Application struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	OwnerTenantID string    `json:"ownerTenantId"`
	Visibility    string    `json:"visibility"`
	Scopes        []string  `json:"scopes"`
	CreatedAt     time.Time `json:"createdAt"`
}

type CreateApplicationInput struct {
	Name       string   `json:"name"`
	Visibility string   `json:"visibility"`
	Scopes     []string `json:"scopes"`
}

type InstallApplicationInput struct {
	ApplicationID string   `json:"applicationId"`
	Scopes        []string `json:"scopes"`
}

type ApplicationInstallation struct {
	ID                 string     `json:"id"`
	ApplicationID      string     `json:"applicationId"`
	Name               string     `json:"name"`
	TenantID           string     `json:"tenantId"`
	AuthorizedScopes   []string   `json:"authorizedScopes"`
	CredentialRevision int64      `json:"credentialRevision"`
	CreatedAt          time.Time  `json:"createdAt"`
	RevokedAt          *time.Time `json:"revokedAt,omitempty"`
}

type ApplicationInstallationCredential struct {
	Installation ApplicationInstallation `json:"installation"`
	ClientID     string                  `json:"clientId"`
	ClientSecret string                  `json:"clientSecret"`
}

// Package identityfixture gives integration tests access to the production
// identity service without making legacy packages depend on the domain.
package identityfixture

import (
	"database/sql"

	"ones.local/backend/internal/domain/identity"
	platformdb "ones.local/backend/internal/platform/db"
)

type Service = identity.Service
type ProjectMemberDeactivation = identity.ProjectMemberDeactivation

type (
	AccountSession                   = identity.AccountSession
	AccountSessionCredential         = identity.AccountSessionCredential
	AccountPasswordSetupInvitation   = identity.AccountPasswordSetupInvitation
	SignInAttempt                    = identity.SignInAttempt
	AccountOrganization              = identity.AccountOrganization
	Member                           = identity.Member
	MemberAccessToken                = identity.MemberAccessToken
	IssuedMemberAccessToken          = identity.IssuedMemberAccessToken
	IssueMemberAccessTokenInput      = identity.IssueMemberAccessTokenInput
	MemberSession                    = identity.MemberSession
	MemberSessionCredential          = identity.MemberSessionCredential
	PasswordLoginInput               = identity.PasswordLoginInput
	PasswordSetup                    = identity.PasswordSetup
	PasswordSetupInvitation          = identity.PasswordSetupInvitation
	TenantProfile                    = identity.TenantProfile
	TenantMember                     = identity.TenantMember
	TenantMemberProfile              = identity.TenantMemberProfile
	CreateTenantMemberInput          = identity.CreateTenantMemberInput
	UpdateTenantMemberProfileInput   = identity.UpdateTenantMemberProfileInput
	CreateTenantInput                = identity.CreateTenantInput
	CreatedTenant                    = identity.CreatedTenant
	OrganizationDepartment           = identity.OrganizationDepartment
	OrganizationDepartmentInput      = identity.OrganizationDepartmentInput
	OrganizationDirectory            = identity.OrganizationDirectory
	OrganizationDirectoryInput       = identity.OrganizationDirectoryInput
	OrganizationReportingLine        = identity.OrganizationReportingLine
	TenantPermissionGroup            = identity.TenantPermissionGroup
	TenantPermissionGroupSummary     = identity.TenantPermissionGroupSummary
	CreateTenantPermissionGroupInput = identity.CreateTenantPermissionGroupInput
	UpdateTenantPermissionGroupInput = identity.UpdateTenantPermissionGroupInput
)

const (
	MemberAccessTokenPrefix  = identity.MemberAccessTokenPrefix
	MemberSessionTokenPrefix = identity.MemberSessionTokenPrefix
	PasswordSetupTokenPrefix = identity.PasswordSetupTokenPrefix
	MemberKindAgent          = identity.MemberKindAgent
	MemberKindHuman          = identity.MemberKindHuman
)

func New(conn *sql.DB) *Service {
	return identity.NewService(platformdb.NewTxManager(conn))
}

func NewWithProjectMemberDeactivation(conn *sql.DB, cleanup ProjectMemberDeactivation) *Service {
	return identity.NewService(platformdb.NewTxManager(conn), identity.WithProjectMemberDeactivation(cleanup))
}

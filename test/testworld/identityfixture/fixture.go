// Package identityfixture gives integration tests access to the production
// identity service without making legacy packages depend on the domain.
package identityfixture

import (
	"database/sql"

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
)

type Service = identity.Service

type ProjectMemberDeactivation = identity.ProjectMemberDeactivation

type (
	AccountSession                   = identitybiz.AccountSession
	AccountSessionCredential         = identitybiz.AccountSessionCredential
	AccountPasswordSetupInvitation   = identitybiz.AccountPasswordSetupInvitation
	SignInAttempt                    = identitybiz.SignInAttempt
	AccountOrganization              = identitybiz.AccountOrganization
	Member                           = identitybiz.Member
	MemberAccessToken                = identitybiz.MemberAccessToken
	IssuedMemberAccessToken          = identitybiz.IssuedMemberAccessToken
	IssueMemberAccessTokenInput      = identitybiz.IssueMemberAccessTokenInput
	MemberSession                    = identitybiz.MemberSession
	MemberSessionCredential          = identitybiz.MemberSessionCredential
	PasswordLoginInput               = identitybiz.PasswordLoginInput
	PasswordSetup                    = identitybiz.PasswordSetup
	PasswordSetupInvitation          = identitybiz.PasswordSetupInvitation
	TenantProfile                    = identitybiz.TenantProfile
	TenantMember                     = identitybiz.TenantMember
	TenantMemberProfile              = identitybiz.TenantMemberProfile
	CreateTenantMemberInput          = identitybiz.CreateTenantMemberInput
	UpdateTenantMemberProfileInput   = identitybiz.UpdateTenantMemberProfileInput
	CreateTenantInput                = identity.CreateTenantInput
	CreatedTenant                    = identity.CreatedTenant
	OrganizationDepartment           = identitybiz.OrganizationDepartment
	OrganizationDepartmentInput      = identitybiz.OrganizationDepartmentInput
	OrganizationDirectory            = identitybiz.OrganizationDirectory
	OrganizationDirectoryInput       = identitybiz.OrganizationDirectoryInput
	OrganizationReportingLine        = identitybiz.OrganizationReportingLine
	TenantPermissionGroup            = identitybiz.TenantPermissionGroup
	TenantPermissionGroupSummary     = identitybiz.TenantPermissionGroupSummary
	CreateTenantPermissionGroupInput = identitybiz.CreateTenantPermissionGroupInput
	UpdateTenantPermissionGroupInput = identitybiz.UpdateTenantPermissionGroupInput
)

const (
	MemberAccessTokenPrefix  = identitybiz.MemberAccessTokenPrefix
	MemberSessionTokenPrefix = identitybiz.MemberSessionTokenPrefix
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

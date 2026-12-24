package identity

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

// TenantLookup resolves request hosts and validates the deployment mode.
type TenantLookup interface {
	TenantBySlug(context.Context, string) (string, error)
	SingleTenant(context.Context) (string, error)
	TenantSlug(context.Context, string) (string, error)
}

// Repo defines the identity operations.
type Repo interface {
	Me(context.Context, authz.Subject) (Member, error)
	ResolveMemberAccessToken(context.Context, string, string) (authz.Subject, error)
	MemberAccessTokens(context.Context, authz.Subject, string) ([]MemberAccessToken, error)
	IssueMemberAccessToken(context.Context, authz.Subject, string, IssueMemberAccessTokenInput) (IssuedMemberAccessToken, error)
	RevokeMemberAccessToken(context.Context, authz.Subject, string, string) error
	PasswordLogin(context.Context, string, PasswordLoginInput) (MemberSessionCredential, error)
	ChangePassword(context.Context, authz.Subject, string, string, string) (MemberSessionCredential, error)
	AccountPasswordLogin(context.Context, string, PasswordLoginInput) (AccountSessionCredential, *MemberSessionCredential, error)
	ResolveAccountSession(context.Context, string) (AccountSession, error)
	RevokeAccountSession(context.Context, string) error
	RenewAccountSession(context.Context, string) (AccountSession, error)
	AccountOrganizations(context.Context, string) ([]AccountOrganization, error)
	ChangeAccountPassword(context.Context, string, string, string) (AccountSessionCredential, error)
	AccountPasswordSetup(context.Context, string) (AccountPasswordSetupInvitation, error)
	CompleteAccountPasswordSetup(context.Context, string, string) (AccountSessionCredential, error)
	RequestVerificationCode(context.Context, string, RequestVerificationCodeInput) (VerificationChallenge, error)
	AccountCodeLogin(context.Context, string, string, string, string) (AccountSessionCredential, *MemberSessionCredential, error)
	ResetAccountPassword(context.Context, string, string, string, string) (AccountSessionCredential, error)
	AccountContacts(context.Context, string) ([]AccountContact, error)
	AddAccountContact(context.Context, string, string, string, string) (AccountContact, error)
	DeleteAccountContact(context.Context, string, string, string) error
	StartSignIn(context.Context, string) (SignInAttempt, error)
	SignInOrganization(context.Context, string) (AccountOrganization, error)
	TenantName(context.Context, string) (string, error)
	IssueSignInTicket(context.Context, string, string) (string, AccountOrganization, error)
	RedeemSignInTicket(context.Context, string, string, string, string) (MemberSessionCredential, error)
	SetTenantMemberLogin(context.Context, authz.Subject, string, string) (TenantMember, error)
	IssuePasswordSetup(context.Context, authz.Subject, string) (PasswordSetup, error)
	MemberPasswordSetup(context.Context, string, string) (PasswordSetupInvitation, error)
	CompleteMemberPasswordSetup(context.Context, string, string, string) (MemberSessionCredential, error)
	ResolveMemberSession(context.Context, string, string) (MemberSession, error)
	RevokeMemberSession(context.Context, string, string) error
	RenewMemberSession(context.Context, string, string) (MemberSession, error)
	ActiveMemberSessions(context.Context, authz.Subject, string) ([]ActiveMemberSession, error)
	EndMemberSession(context.Context, authz.Subject, string, string) error
	EndOtherMemberSessions(context.Context, authz.Subject, string) error
	SetTenantMemberRole(context.Context, authz.Subject, string, string, string, string) (TenantMember, error)
	TenantProfile(context.Context, authz.Subject) (TenantProfile, error)
	TenantMembers(context.Context, authz.Subject) ([]TenantMember, error)
	TenantMember(context.Context, authz.Subject, string) (TenantMember, error)
	CreateTenantMember(context.Context, authz.Subject, string, CreateTenantMemberInput) (TenantMember, error)
	UpdateTenantMemberProfile(context.Context, authz.Subject, string, string, UpdateTenantMemberProfileInput) (TenantMember, error)
	SetTenantMemberActive(context.Context, authz.Subject, string, string, bool) (TenantMember, error)
	OrganizationDirectory(context.Context, authz.Subject) (OrganizationDirectory, error)
	ReplaceOrganizationDirectory(context.Context, authz.Subject, string, OrganizationDirectoryInput) (OrganizationDirectory, error)
	TenantPermissionGroups(context.Context, authz.Subject) ([]TenantPermissionGroupSummary, error)
	TenantPermissionGroup(context.Context, authz.Subject, string) (TenantPermissionGroup, error)
	CreateTenantPermissionGroup(context.Context, authz.Subject, string, CreateTenantPermissionGroupInput) (TenantPermissionGroup, error)
	UpdateTenantPermissionGroup(context.Context, authz.Subject, string, string, UpdateTenantPermissionGroupInput) (TenantPermissionGroup, error)
}

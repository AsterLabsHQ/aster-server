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
	CreateAccountOrganization(context.Context, string, string, bool, CreateAccountOrganizationInput) (CreatedAccountOrganization, error)
	PlatformSettings(context.Context, string, bool) (PlatformSettings, error)
	UpdatePlatformSettings(context.Context, string, string, PlatformSettings) (PlatformSettings, error)
	AccountSignInOptions(context.Context, bool) (AccountSignInOptions, error)
	ChangeAccountPassword(context.Context, string, string, string) (AccountSessionCredential, error)
	AccountPasswordSetup(context.Context, string) (AccountPasswordSetupInvitation, error)
	CompleteAccountPasswordSetup(context.Context, string, string) (AccountSessionCredential, error)
	RequestVerificationCode(context.Context, string, RequestVerificationCodeInput) (VerificationChallenge, error)
	AccountCodeLogin(context.Context, string, string, string, string) (AccountSessionCredential, *MemberSessionCredential, error)
	RegisterAccount(context.Context, bool, RegisterAccountInput, string) (AccountSessionCredential, error)
	ResetAccountPassword(context.Context, string, string, string, string) (AccountSessionCredential, error)
	AccountContacts(context.Context, string) ([]AccountContact, error)
	AddAccountContact(context.Context, string, string, string, string) (AccountContact, error)
	DeleteAccountContact(context.Context, string, string, string) error
	StartSignIn(context.Context, string) (SignInAttempt, error)
	SignInOrganization(context.Context, string) (AccountOrganization, error)
	SignInMethods(context.Context, string) (SignInMethods, error)
	StartConnectionSignIn(ctx context.Context, tenantID, connectionID, callbackOrigin string) (ConnectionStart, error)
	StartIdentityLink(ctx context.Context, actor authz.Subject, connectionID, callbackOrigin string) (ConnectionStart, error)
	StartConnectionTest(ctx context.Context, actor authz.Subject, sessionToken, connectionID, callbackOrigin string) (ConnectionStart, error)
	CompleteConnection(ctx context.Context, tenantID, connectionID, callbackOrigin, requestID string, input ConnectionReturn) (ConnectionOutcome, error)
	IdentityLinks(context.Context, authz.Subject) ([]IdentityLink, error)
	RemoveIdentityLink(ctx context.Context, actor authz.Subject, requestID, connectionID string) error
	IdentityConnections(context.Context, authz.Subject) ([]IdentityConnection, error)
	IdentityConnection(context.Context, authz.Subject, string) (IdentityConnection, error)
	CreateIdentityConnection(ctx context.Context, actor authz.Subject, requestID, sessionToken string, input IdentityConnectionInput) (IdentityConnection, error)
	UpdateIdentityConnection(ctx context.Context, actor authz.Subject, requestID, sessionToken, id string, input IdentityConnectionInput) (IdentityConnection, error)
	SetIdentityConnectionActive(ctx context.Context, actor authz.Subject, requestID, sessionToken, id string, active bool) (IdentityConnection, error)
	DeleteIdentityConnection(ctx context.Context, actor authz.Subject, requestID, sessionToken, id string) error
	SignInPolicy(context.Context, authz.Subject) (SignInPolicy, error)
	UpdateSignInPolicy(ctx context.Context, actor authz.Subject, requestID, sessionToken string, input SignInPolicyInput) (SignInPolicy, error)
	TenantDomains(context.Context, authz.Subject) ([]TenantDomain, error)
	CreateTenantDomain(ctx context.Context, actor authz.Subject, requestID, sessionToken, domain string) (TenantDomain, error)
	VerifyTenantDomain(ctx context.Context, actor authz.Subject, requestID, sessionToken, domain string) (TenantDomain, error)
	DeleteTenantDomain(ctx context.Context, actor authz.Subject, requestID, sessionToken, domain string) error
	IssueSignInTicket(ctx context.Context, accountToken string, input SignInTicketInput) (string, AccountOrganization, error)
	RedeemSignInTicket(ctx context.Context, tenantID, state, ticket, browserToken, requestID string) (MemberSessionCredential, error)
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
	TenantInvitations(context.Context, authz.Subject, TenantInvitationListQuery) (TenantInvitationPage, error)
	CreateTenantInvitations(context.Context, authz.Subject, string, string, CreateTenantInvitationsInput) ([]TenantInvitation, error)
	ResendTenantInvitation(context.Context, authz.Subject, string, string, string) (TenantInvitation, error)
	RevokeTenantInvitation(context.Context, authz.Subject, string, string) error
	InspectInvitation(context.Context, string) (InvitationInspection, error)
	AccountInvitations(context.Context, string) ([]AccountInvitation, error)
	AcceptAccountInvitation(context.Context, string, string, string) (AcceptedInvitation, error)
	DeclineAccountInvitation(context.Context, string, string, string) error
	OrganizationDirectory(context.Context, authz.Subject) (OrganizationDirectory, error)
	ReplaceOrganizationDirectory(context.Context, authz.Subject, string, OrganizationDirectoryInput) (OrganizationDirectory, error)
	TenantPermissionGroups(context.Context, authz.Subject) ([]TenantPermissionGroupSummary, error)
	TenantPermissionGroup(context.Context, authz.Subject, string) (TenantPermissionGroup, error)
	CreateTenantPermissionGroup(context.Context, authz.Subject, string, CreateTenantPermissionGroupInput) (TenantPermissionGroup, error)
	UpdateTenantPermissionGroup(context.Context, authz.Subject, string, string, UpdateTenantPermissionGroupInput) (TenantPermissionGroup, error)
}

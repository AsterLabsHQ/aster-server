package identity

import (
	"time"

	"github.com/google/uuid"
)

const (
	InvitationStatusPending  = "pending"
	InvitationStatusExpired  = "expired"
	InvitationStatusAccepted = "accepted"
	InvitationStatusDeclined = "declined"
	InvitationStatusRevoked  = "revoked"
)

type InvitationRoleGrant struct {
	SpaceID   string `json:"spaceId,omitempty"`
	ProjectID string `json:"projectId,omitempty"`
	Role      string `json:"role"`
}

// AcceptedInvitationRoles names the roles that the inviter gives a new member.
type AcceptedInvitationRoles struct {
	TenantID        string
	InvitationID    uuid.UUID
	InviterMemberID string
	MemberID        string
	Grants          []InvitationRoleGrant
}

type TenantInvitationActor struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type TenantInvitation struct {
	ID         string                `json:"id"`
	Target     string                `json:"target"`
	RoleGrants []InvitationRoleGrant `json:"roleGrants"`
	InvitedBy  TenantInvitationActor `json:"invitedBy"`
	Status     string                `json:"status"`
	CreatedAt  time.Time             `json:"createdAt"`
	ExpiresAt  time.Time             `json:"expiresAt"`
}

type TenantInvitationPage struct {
	Items      []TenantInvitation `json:"items"`
	NextCursor string             `json:"nextCursor,omitempty"`
}

type TenantInvitationListQuery struct {
	Limit  int
	Cursor string
}

type CreateTenantInvitationsInput struct {
	Targets    []string              `json:"targets"`
	RoleGrants []InvitationRoleGrant `json:"roleGrants,omitempty"`
}

type InvitationInspectOrganization struct {
	Name string `json:"name"`
}

type InvitationInspection struct {
	Organization InvitationInspectOrganization `json:"organization"`
	Target       string                        `json:"target"`
	ExpiresAt    time.Time                     `json:"expiresAt"`
}

type AccountInvitationOrganization struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type AccountInvitation struct {
	ID           string                        `json:"id"`
	Organization AccountInvitationOrganization `json:"organization"`
	InviterName  string                        `json:"inviterName"`
	ExpiresAt    time.Time                     `json:"expiresAt"`
}

type AcceptedInvitation struct {
	TenantID string `json:"tenantId"`
	MemberID string `json:"memberId"`
}

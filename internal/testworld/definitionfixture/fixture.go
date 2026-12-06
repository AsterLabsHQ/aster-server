// Package definitionfixture composes the production space governance services
// for integration tests without making their packages depend on Definition.
package definitionfixture

import (
	"database/sql"

	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/domain/identity"
	platformdb "ones.local/backend/internal/platform/db"
)

type (
	Actor                               = definition.Actor
	Service                             = definition.Service
	ProjectBusinessLineAccess           = definition.ProjectBusinessLineAccess
	Space                               = definition.Space
	SpaceMember                         = definition.SpaceMember
	Member                              = definition.Member
	SpaceSettings                       = definition.SpaceSettings
	UpdateSpaceSettingsInput            = definition.UpdateSpaceSettingsInput
	RecordPageQuery                     = definition.RecordPageQuery
	SpaceRecycleBinEntry                = definition.SpaceRecycleBinEntry
	SpaceRecycleBinPage                 = definition.SpaceRecycleBinPage
	DeleteSpaceInput                    = definition.DeleteSpaceInput
	SpaceAccessPolicy                   = definition.SpaceAccessPolicy
	ReplaceSpaceAccessPolicyInput       = definition.ReplaceSpaceAccessPolicyInput
	SpaceAccessRequest                  = definition.SpaceAccessRequest
	SpaceAccessRequestQuery             = definition.SpaceAccessRequestQuery
	SpaceAccessRequestPage              = definition.SpaceAccessRequestPage
	SubmitSpaceAccessRequestInput       = definition.SubmitSpaceAccessRequestInput
	DecideSpaceAccessRequestInput       = definition.DecideSpaceAccessRequestInput
	SpaceAuditQuery                     = definition.SpaceAuditQuery
	SpaceAuditPage                      = definition.SpaceAuditPage
	SpaceAuditDetail                    = definition.SpaceAuditDetail
	SpaceAuditEntry                     = definition.SpaceAuditEntry
	SpaceDepartmentGrants               = definition.SpaceDepartmentGrants
	SpaceDepartmentGrantsInput          = definition.SpaceDepartmentGrantsInput
	SpaceUserGroupDirectory             = definition.SpaceUserGroupDirectory
	SpaceSystemUserGroup                = definition.SpaceSystemUserGroup
	PermissionGroupUsageQuery           = definition.PermissionGroupUsageQuery
	PermissionGroupUsagePage            = definition.PermissionGroupUsagePage
	PermissionGroupUsageSource          = definition.PermissionGroupUsageSource
	PermissionGroupUsageReference       = definition.PermissionGroupUsageReference
	PermissionGroupHistoricalUsageQuery = definition.PermissionGroupHistoricalUsageQuery
	PermissionGroupHistoricalUsagePage  = definition.PermissionGroupHistoricalUsagePage
	PermissionGroupHistoricalReference  = definition.PermissionGroupHistoricalReference
	OrganizationDepartmentOption        = definition.OrganizationDepartmentOption
	BusinessLineDefinition              = definition.BusinessLineDefinition
	BusinessLine                        = definition.BusinessLine
	BusinessLineDirectory               = definition.BusinessLineDirectory
	ReplaceBusinessLineDirectoryInput   = definition.ReplaceBusinessLineDirectoryInput
	BusinessLineNodeGrant               = definition.BusinessLineNodeGrant
	BusinessLineNodeGrants              = definition.BusinessLineNodeGrants
	ReplaceBusinessLineNodeGrantsInput  = definition.ReplaceBusinessLineNodeGrantsInput
)

func New(conn *sql.DB, access ProjectBusinessLineAccess) *Service {
	tx := platformdb.NewTxManager(conn)
	return definition.NewService(tx,
		definition.WithSpacePermissionGroupMutations(identity.NewService(tx)),
		definition.WithProjectBusinessLineAccess(access))
}

var (
	AppendSpaceEventTx               = definition.AppendSpaceEventTx
	AppendNotificationChannelAuditTx = definition.AppendNotificationChannelAuditTx
)

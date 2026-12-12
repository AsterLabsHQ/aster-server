// Package definitionfixture composes the production space and project governance
// services for integration tests without making their packages depend on Definition.
package definitionfixture

import (
	"database/sql"

	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/domain/identity"
	domainnotification "ones.local/backend/internal/domain/notification"
	domainplanning "ones.local/backend/internal/domain/planning"
	domainsearch "ones.local/backend/internal/domain/search"
	domainviews "ones.local/backend/internal/domain/views"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	platformdb "ones.local/backend/internal/platform/db"
)

type (
	Actor                               = definition.Actor
	Option                              = definition.Option
	Service                             = definition.Service
	Project                             = definition.Project
	ProjectBusinessLineAccess           = definition.ProjectBusinessLineAccess
	ProjectEventAppender                = definition.ProjectEventAppender
	ProjectMemberWorkItemCleanup        = definition.ProjectMemberWorkItemCleanup
	ProjectRecycleBinEntry              = definition.ProjectRecycleBinEntry
	ProjectRecycleBinPage               = definition.ProjectRecycleBinPage
	ProjectMember                       = definition.ProjectMember
	ProjectPermissionPreviewInput       = definition.ProjectPermissionPreviewInput
	ProjectPermissionPreview            = definition.ProjectPermissionPreview
	ProjectPermissionModule             = definition.ProjectPermissionModule
	ProjectPermissionDecision           = definition.ProjectPermissionDecision
	ProjectRecordPermissionPreview      = definition.ProjectRecordPermissionPreview
	ProjectPermissionField              = definition.ProjectPermissionField
	ProjectConfigurationAuditQuery      = definition.ProjectConfigurationAuditQuery
	ProjectConfigurationAuditEntry      = definition.ProjectConfigurationAuditEntry
	ProjectConfigurationAuditPage       = definition.ProjectConfigurationAuditPage
	ProjectConfigurationAuditDetail     = definition.ProjectConfigurationAuditDetail
	SpaceMember                         = definition.SpaceMember
	Member                              = definition.Member
	SpaceSettings                       = definition.SpaceSettings
	UpdateSpaceSettingsInput            = definition.UpdateSpaceSettingsInput
	RecordPageQuery                     = definition.RecordPageQuery
	SpaceRecycleBinEntry                = definition.SpaceRecycleBinEntry
	SpaceRecycleBinPage                 = definition.SpaceRecycleBinPage
	DeleteSpaceInput                    = definition.DeleteSpaceInput
	ReplaceSpaceAccessPolicyInput       = definition.ReplaceSpaceAccessPolicyInput
	SpaceAccessRequest                  = definition.SpaceAccessRequest
	SpaceAccessRequestQuery             = definition.SpaceAccessRequestQuery
	SpaceAccessRequestPage              = definition.SpaceAccessRequestPage
	SubmitSpaceAccessRequestInput       = definition.SubmitSpaceAccessRequestInput
	DecideSpaceAccessRequestInput       = definition.DecideSpaceAccessRequestInput
	SpaceAuditQuery                     = definition.SpaceAuditQuery
	SpaceAuditEntry                     = definition.SpaceAuditEntry
	SpaceDepartmentGrantsInput          = definition.SpaceDepartmentGrantsInput
	PermissionGroupUsageQuery           = definition.PermissionGroupUsageQuery
	PermissionGroupUsagePage            = definition.PermissionGroupUsagePage
	PermissionGroupUsageSource          = definition.PermissionGroupUsageSource
	PermissionGroupUsageReference       = definition.PermissionGroupUsageReference
	PermissionGroupHistoricalUsageQuery = definition.PermissionGroupHistoricalUsageQuery
	PermissionGroupHistoricalUsagePage  = definition.PermissionGroupHistoricalUsagePage
	PermissionGroupHistoricalReference  = definition.PermissionGroupHistoricalReference
	ReplaceBusinessLineDirectoryInput   = definition.ReplaceBusinessLineDirectoryInput
	BusinessLineNodeGrant               = definition.BusinessLineNodeGrant
	BusinessLineNodeGrants              = definition.BusinessLineNodeGrants
	ReplaceBusinessLineNodeGrantsInput  = definition.ReplaceBusinessLineNodeGrantsInput
)

func New(conn *sql.DB, access ProjectBusinessLineAccess, options ...Option) *Service {
	tx := platformdb.NewTxManager(conn)
	all := make([]Option, 0, len(options)+7)
	all = append(all,
		definition.WithSpacePermissionGroupMutations(identity.NewService(tx)),
		definition.WithProjectBusinessLineAccess(access),
		definition.WithSearchWriter(domainsearch.Writer()),
		definition.WithNotificationWriter(domainnotification.Writer()),
		definition.WithViewsWriter(domainviews.Writer()),
		definition.WithRecordNumberSeriesWriter(domainworkitem.PersistRecordNumberSeriesTx),
		definition.WithProjectRoleDefaultCollaborator(domainworkitem.ProjectRoleDefaultCollaborator()),
	)
	all = append(all, options...)
	return definition.NewService(tx, all...)
}

func NewPlanningWriter(events planningcontract.ProjectEventWriter) planningcontract.DateRuleBindingsWriter {
	return domainplanning.NewDateRuleBindingsWriter(events, domainworkitem.NodeReader(domainplanning.NodeStartWriter()))
}

var (
	AppendSpaceEventTx                 = definition.AppendSpaceEventTx
	AppendNotificationChannelAuditTx   = definition.AppendNotificationChannelAuditTx
	RecordFlowWriter                   = definition.RecordFlowWriter
	WithPlanningWriter                 = definition.WithPlanningWriter
	WithCrossSpaceHooks                = definition.WithCrossSpaceHooks
	WithRecordNumberSeriesWriter       = definition.WithRecordNumberSeriesWriter
	WithTemplateSampleSeeder           = definition.WithTemplateSampleSeeder
	WithProjectRoleDefaultCollaborator = definition.WithProjectRoleDefaultCollaborator
	WithWorkflowUpgradeBatchExecutor   = definition.WithWorkflowUpgradeBatchExecutor
	WithProjectEventAppender           = definition.WithProjectEventAppender
	WithProjectMemberWorkItemCleanup   = definition.WithProjectMemberWorkItemCleanup
)

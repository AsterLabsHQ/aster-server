// Package definitionfixture composes the production space and project governance
// services for integration tests without making their packages depend on Definition.
package definitionfixture

import (
	"database/sql"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	notificationdata "github.com/AsterLabsHQ/aster-server/internal/data/notification"
	planningdata "github.com/AsterLabsHQ/aster-server/internal/data/planning"
	searchdata "github.com/AsterLabsHQ/aster-server/internal/data/search"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	viewsdata "github.com/AsterLabsHQ/aster-server/internal/data/views"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

type (
	Actor                               = definitionbiz.Actor
	Option                              = definition.Option
	Service                             = definition.Service
	Project                             = definitionbiz.Project
	ProjectSettings                     = definitionbiz.ProjectSettings
	UpdateProjectSettingsInput          = definitionbiz.UpdateProjectSettingsInput
	ProjectBusinessLineAccess           = definition.ProjectBusinessLineAccess
	ProjectEventAppender                = definition.ProjectEventAppender
	ProjectMemberWorkItemCleanup        = definition.ProjectMemberWorkItemCleanup
	ProjectRecycleBinEntry              = definitionbiz.ProjectRecycleBinEntry
	ProjectRecycleBinPage               = definitionbiz.ProjectRecycleBinPage
	ProjectMember                       = definitionbiz.ProjectMember
	ProjectPermissionPreviewInput       = definitionbiz.ProjectPermissionPreviewInput
	ProjectPermissionPreview            = definitionbiz.ProjectPermissionPreview
	ProjectPermissionModule             = definitionbiz.ProjectPermissionModule
	ProjectPermissionDecision           = definitionbiz.ProjectPermissionDecision
	ProjectRecordPermissionPreview      = definitionbiz.ProjectRecordPermissionPreview
	ProjectPermissionField              = definitionbiz.ProjectPermissionField
	ProjectConfigurationAuditQuery      = definitionbiz.ProjectConfigurationAuditQuery
	ProjectConfigurationAuditEntry      = definitionbiz.ProjectConfigurationAuditEntry
	ProjectConfigurationAuditPage       = definitionbiz.ProjectConfigurationAuditPage
	ProjectConfigurationAuditDetail     = definitionbiz.ProjectConfigurationAuditDetail
	SpaceMember                         = definitionbiz.SpaceMember
	SpaceMemberDepartment               = definitionbiz.SpaceMemberDepartment
	Member                              = definitionbiz.Member
	SpaceSettings                       = definitionbiz.SpaceSettings
	UpdateSpaceSettingsInput            = definitionbiz.UpdateSpaceSettingsInput
	RecordPageQuery                     = definitionbiz.RecordPageQuery
	SpaceRecycleBinEntry                = definitionbiz.SpaceRecycleBinEntry
	SpaceRecycleBinPage                 = definitionbiz.SpaceRecycleBinPage
	DeleteSpaceInput                    = definitionbiz.DeleteSpaceInput
	ReplaceSpaceAccessPolicyInput       = definitionbiz.ReplaceSpaceAccessPolicyInput
	SpaceAccessRequest                  = definitionbiz.SpaceAccessRequest
	SpaceAccessRequestQuery             = definitionbiz.SpaceAccessRequestQuery
	SpaceAccessRequestPage              = definitionbiz.SpaceAccessRequestPage
	SubmitSpaceAccessRequestInput       = definitionbiz.SubmitSpaceAccessRequestInput
	DecideSpaceAccessRequestInput       = definitionbiz.DecideSpaceAccessRequestInput
	SpaceAuditQuery                     = definitionbiz.SpaceAuditQuery
	SpaceAuditEntry                     = definitionbiz.SpaceAuditEntry
	SpaceDepartmentGrantsInput          = definitionbiz.SpaceDepartmentGrantsInput
	PermissionGroupUsageQuery           = definitionbiz.PermissionGroupUsageQuery
	PermissionGroupUsagePage            = definitionbiz.PermissionGroupUsagePage
	PermissionGroupUsageSource          = definitionbiz.PermissionGroupUsageSource
	PermissionGroupUsageReference       = definitionbiz.PermissionGroupUsageReference
	PermissionGroupHistoricalUsageQuery = definitionbiz.PermissionGroupHistoricalUsageQuery
	PermissionGroupHistoricalUsagePage  = definitionbiz.PermissionGroupHistoricalUsagePage
	PermissionGroupHistoricalReference  = definitionbiz.PermissionGroupHistoricalReference
	ReplaceBusinessLineDirectoryInput   = definitionbiz.ReplaceBusinessLineDirectoryInput
	BusinessLineNodeGrant               = definitionbiz.BusinessLineNodeGrant
	BusinessLineNodeGrants              = definitionbiz.BusinessLineNodeGrants
	ReplaceBusinessLineNodeGrantsInput  = definitionbiz.ReplaceBusinessLineNodeGrantsInput
)

func New(conn *sql.DB, access ProjectBusinessLineAccess, options ...Option) *Service {
	tx := platformdb.NewTxManager(conn)
	all := make([]Option, 0, len(options)+8)
	all = append(all,
		definition.WithSpacePermissionGroupMutations(identity.NewService(tx)),
		definition.WithProjectBusinessLineAccess(access),
		definition.WithSearchWriter(searchdata.Writer()),
		definition.WithNotificationWriter(notificationdata.Writer()),
		definition.WithViewsWriter(viewsdata.Writer()),
		definition.WithRecordNumberSeriesWriter(workitemdata.PersistRecordNumberSeriesTx),
		definition.WithRecordPresetCleaner(workitemdata.DeleteRecordPresetsForTypesTx),
		definition.WithProjectRoleDefaultCollaborator(workitemdata.ProjectRoleDefaultCollaborator()),
	)
	all = append(all, options...)
	return definition.NewService(tx, all...)
}

func NewPlanningWriter(events planningtx.ProjectEventWriter) planningtx.DateRuleBindingsWriter {
	return planningdata.NewDateRuleBindingsWriter(events, workitemdata.NodeReader(planningdata.NodeStartWriter()))
}

var (
	AppendSpaceEventTx                 = definition.AppendSpaceEventTx
	AppendNotificationChannelAuditTx   = definition.AppendNotificationChannelAuditTx
	RecordFlowWriter                   = definition.RecordFlowWriter
	WithPlanningWriter                 = definition.WithPlanningWriter
	WithCrossSpaceHooks                = definition.WithCrossSpaceHooks
	WithRecordNumberSeriesWriter       = definition.WithRecordNumberSeriesWriter
	WithRecordPresetCleaner            = definition.WithRecordPresetCleaner
	WithTemplateSampleSeeder           = definition.WithTemplateSampleSeeder
	WithProjectRoleDefaultCollaborator = definition.WithProjectRoleDefaultCollaborator
	WithWorkflowUpgradeBatchExecutor   = definition.WithWorkflowUpgradeBatchExecutor
	WithProjectEventAppender           = definition.WithProjectEventAppender
	WithProjectMemberWorkItemCleanup   = definition.WithProjectMemberWorkItemCleanup
)

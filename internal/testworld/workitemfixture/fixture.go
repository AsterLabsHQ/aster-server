// Package workitemfixture connects integration tests to the extracted workitem domain.
package workitemfixture

import (
	"database/sql"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/domain/automation"
	"ones.local/backend/internal/domain/planning"
	domainsearch "ones.local/backend/internal/domain/search"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/usecase/workitemcreate"
	"ones.local/backend/internal/workitemkit"
)

const (
	MaxRecordCommentBodyBytes   = domainworkitem.MaxRecordCommentBodyBytes
	MaxRecordCommentMentions    = domainworkitem.MaxRecordCommentMentions
	MaxWorkItemAttachmentBytes  = domainworkitem.MaxWorkItemAttachmentBytes
	MaxRelatedViewAttachTargets = domainworkitem.MaxRelatedViewAttachTargets
)

type (
	Service                                = domainworkitem.Service
	Actor                                  = domainworkitem.Actor
	Option                                 = domainworkitem.Option
	RecordPageQuery                        = domainworkitem.RecordPageQuery
	Member                                 = domainworkitem.Member
	RecordComment                          = domainworkitem.RecordComment
	RecordCommentPage                      = domainworkitem.RecordCommentPage
	CreateRecordCommentInput               = domainworkitem.CreateRecordCommentInput
	UpdateRecordCommentInput               = domainworkitem.UpdateRecordCommentInput
	RecordCommentMentionEventData          = domainworkitem.RecordCommentMentionEventData
	RecordFollower                         = domainworkitem.RecordFollower
	RecordFollowerPage                     = domainworkitem.RecordFollowerPage
	FollowedRecordQuery                    = domainworkitem.FollowedRecordQuery
	FollowedRecord                         = domainworkitem.FollowedRecord
	FollowedRecordPage                     = domainworkitem.FollowedRecordPage
	WorkItemAttachment                     = domainworkitem.WorkItemAttachment
	ProjectRoleDefaultBinding              = domainworkitem.ProjectRoleDefaultBinding
	ProjectRoleDefaultBindings             = domainworkitem.ProjectRoleDefaultBindings
	ReplaceProjectRoleDefaultBindingsInput = domainworkitem.ReplaceProjectRoleDefaultBindingsInput
	ProjectEventResource                   = domainworkitem.ProjectEventResource
	ProjectEventWriter                     = domainworkitem.ProjectEventWriter
	ProjectEventWriterFunc                 = domainworkitem.ProjectEventWriterFunc
	ProjectEventWriterWithChanges          = workitemkit.ProjectEventWriterWithChanges
	PlanningHooks                          = domainworkitem.PlanningHooks
	WorkItemRevision                       = domainworkitem.WorkItemRevision
	Link                                   = domainworkitem.Link
	CreateLinkInput                        = domainworkitem.CreateLinkInput
	CreateRecordInitialLink                = domainworkitem.CreateRecordInitialLink
	RecordFormWorkflow                     = domainworkitem.RecordFormWorkflow
	ReplaceLinkInput                       = domainworkitem.ReplaceLinkInput
	RecordLinkEndpoint                     = domainworkitem.RecordLinkEndpoint
	RecordLinkViewColumn                   = domainworkitem.RecordLinkViewColumn
	RecordLinkViewField                    = domainworkitem.RecordLinkViewField
	RecordLinkQueryInput                   = domainworkitem.RecordLinkQueryInput
	RecordLinkItem                         = domainworkitem.RecordLinkItem
	RecordLinkPage                         = domainworkitem.RecordLinkPage
	RecordLinkCandidateQuery               = domainworkitem.RecordLinkCandidateQuery
	RecordLinkCandidate                    = domainworkitem.RecordLinkCandidate
	RecordLinkCandidatePage                = domainworkitem.RecordLinkCandidatePage
	RecordLinkViewAttachGuard              = domainworkitem.RecordLinkViewAttachGuard
	CreateRecordLinkFromViewInput          = domainworkitem.CreateRecordLinkFromViewInput
	RecordLinkViewCreateOptions            = domainworkitem.RecordLinkViewCreateOptions
	RelatedViewAttachTarget                = domainworkitem.RelatedViewAttachTarget
	RelatedViewAttachPreview               = domainworkitem.RelatedViewAttachPreview
	RelatedViewAttachPreviewItem           = domainworkitem.RelatedViewAttachPreviewItem
	RelatedViewFieldAdjustment             = domainworkitem.RelatedViewFieldAdjustment
	RecordQueryFilter                      = domainworkitem.RecordQueryFilter
	RecordRelatedViewOperations            = domainworkitem.RecordRelatedViewOperations
	RecordRelatedViewSettings              = domainworkitem.RecordRelatedViewSettings
	RecordRelatedViewColumn                = domainworkitem.RecordRelatedViewColumn
	RecordRelatedViewItem                  = domainworkitem.RecordRelatedViewItem
	RecordRelatedViewPage                  = domainworkitem.RecordRelatedViewPage
	RecordRelatedViewQuery                 = domainworkitem.RecordRelatedViewQuery
	RecordTreeQuery                        = domainworkitem.RecordTreeQuery
	RecordTreePage                         = domainworkitem.RecordTreePage
	RecordTreeRow                          = domainworkitem.RecordTreeRow
	WorkItemQuerySnapshot                  = domainworkitem.WorkItemQuerySnapshot
	RecordValuesUpdateInput                = domainworkitem.RecordValuesUpdateInput
	DetailTreeQueryInput                   = domainworkitem.DetailTreeQueryInput
	LinkCollaborators                      = domainworkitem.LinkCollaborators
	Schedule                               = domainworkitem.Schedule
	RecordHierarchyParent                  = domainworkitem.RecordHierarchyParent
	CreatedTaskTemplateApplication         = domainworkitem.CreatedTaskTemplateApplication
	Record                                 = domainworkitem.Record
	WorkItemSnapshot                       = domainworkitem.WorkItemSnapshot
	Workspace                              = domainworkitem.Workspace
	MyWorkQuery                            = domainworkitem.MyWorkQuery
	MyWorkItem                             = domainworkitem.MyWorkItem
	MyWorkPage                             = domainworkitem.MyWorkPage
	ProjectRecordSchema                    = domainworkitem.ProjectRecordSchema
	RecordSchemaType                       = domainworkitem.RecordSchemaType
	RecordSchemaWorkflow                   = domainworkitem.RecordSchemaWorkflow
	RecordForm                             = domainworkitem.RecordForm
	RecordBusinessLineCreateForm           = domainworkitem.RecordBusinessLineCreateForm
	RecordFormField                        = domainworkitem.RecordFormField
	RecordFormCrossSpaceField              = domainworkitem.RecordFormCrossSpaceField
	RecordRoleAppearanceOption             = domainworkitem.RecordRoleAppearanceOption
	RecordDetailLayout                     = domainworkitem.RecordDetailLayout
	RecordDetailTab                        = domainworkitem.RecordDetailTab
	RecordDetailRelatedView                = domainworkitem.RecordDetailRelatedView
	RecordDetailRelatedViewSource          = domainworkitem.RecordDetailRelatedViewSource
	RecordDetailRelatedViewColumn          = domainworkitem.RecordDetailRelatedViewColumn
	RecordRollups                          = domainworkitem.RecordRollups
	RecordRollupItem                       = domainworkitem.RecordRollupItem
	ArchivedRecordPage                     = domainworkitem.ArchivedRecordPage
	RecordHistoryChange                    = domainworkitem.RecordHistoryChange
	RecordHistoryActor                     = domainworkitem.RecordHistoryActor
	RecordHistoryEntry                     = domainworkitem.RecordHistoryEntry
	RecordHistoryPage                      = domainworkitem.RecordHistoryPage
	CreateWorkItemInput                    = domainworkitem.CreateWorkItemInput
	CreateRecordTaskTemplateInput          = domainworkitem.CreateRecordTaskTemplateInput
	TaskTemplateItemAssignments            = domainworkitem.TaskTemplateItemAssignments
	UpdateWorkItemInput                    = domainworkitem.UpdateWorkItemInput
	UpdateRecordTxInput                    = workitemkit.UpdateRecordTxInput
	RecordRecycleBinEntry                  = domainworkitem.RecordRecycleBinEntry
	RecordRecycleBinPage                   = domainworkitem.RecordRecycleBinPage
	WorkItemBatchItem                      = domainworkitem.WorkItemBatchItem
	WorkItemBatchResult                    = domainworkitem.WorkItemBatchResult
	RecordBatchUpdateInput                 = domainworkitem.RecordBatchUpdateInput
	RecordBatchUpdatePreview               = domainworkitem.RecordBatchUpdatePreview
	RecordBatchUpdatePreviewItem           = domainworkitem.RecordBatchUpdatePreviewItem
	RecordBatchTransitionInput             = domainworkitem.RecordBatchTransitionInput
	RecordBatchTransitionItem              = domainworkitem.RecordBatchTransitionItem
	RecordBatchLifecycleInput              = domainworkitem.RecordBatchLifecycleInput
	RecordBatchLifecyclePreview            = domainworkitem.RecordBatchLifecyclePreview
	RecordBatchLifecyclePreviewItem        = domainworkitem.RecordBatchLifecyclePreviewItem
	RecordBatchLifecycleResult             = domainworkitem.RecordBatchLifecycleResult
	RecordNodeActionInput                  = domainworkitem.RecordNodeActionInput
	RecordBatchNodeActionInput             = domainworkitem.RecordBatchNodeActionInput
	RecordBatchNodeActionItem              = domainworkitem.RecordBatchNodeActionItem
	RecordNodeIntentReceipt                = domainworkitem.RecordNodeIntentReceipt
	RecordNodeFlow                         = domainworkitem.RecordNodeFlow
	RecordNodeRevision                     = domainworkitem.RecordNodeRevision
	SetRecordNodeAssigneesInput            = domainworkitem.SetRecordNodeAssigneesInput
	RecordWorkflowMigrationInput           = domainworkitem.RecordWorkflowMigrationInput
	RecordWorkflowMigrationPreview         = domainworkitem.RecordWorkflowMigrationPreview
	RecordWorkflowMigrationResult          = domainworkitem.RecordWorkflowMigrationResult
	RecordWorkflowMigrationOutcome         = domainworkitem.RecordWorkflowMigrationOutcome
	NotificationIntentReader               = workitemkit.NotificationIntentReader
	CrossSpaceEventAudit                   = workitemkit.CrossSpaceEventAudit
	Writer                                 = workitemkit.Writer
	NativeNodeFixture                      = domainworkitem.NativeNodeFixture
)

var (
	AuthorizeWorkTimeRecordReadTx     = domainworkitem.AuthorizeWorkTimeRecordReadTx
	AuthorizeWorkTimeSummaryReadTx    = domainworkitem.AuthorizeWorkTimeSummaryReadTx
	AuthorizeWorkTimeWriteTx          = domainworkitem.AuthorizeWorkTimeWriteTx
	LookupWorkTimeIdempotencyTx       = domainworkitem.LookupWorkTimeIdempotencyTx
	SaveWorkTimeIdempotencyTx         = domainworkitem.SaveWorkTimeIdempotencyTx
	AuthorizeRecordNodePersonalPlanTx = domainworkitem.AuthorizeRecordNodePersonalPlanTx
	NewNativeNodeFixture              = domainworkitem.NewNativeNodeFixture
	WithSearchWriter                  = domainworkitem.WithSearchWriter
	WithRecordFlowWriter              = domainworkitem.WithRecordFlowWriter
	WithReviewWriter                  = domainworkitem.WithReviewWriter
	WithCrossSpaceHooks               = domainworkitem.WithCrossSpaceHooks
	WithPlanningHooks                 = domainworkitem.WithPlanningHooks
	WithProjectEvents                 = domainworkitem.WithProjectEvents
	WithLinkCollaborators             = domainworkitem.WithLinkCollaborators
	WithNotificationIntentReader      = domainworkitem.WithNotificationIntentReader
	WithNotificationWriter            = domainworkitem.WithNotificationWriter
	ValidRecordCommentID              = domainworkitem.ValidRecordCommentID
	ValidWorkItemID                   = domainworkitem.ValidWorkItemID
	ValidateRecordCommentMentionIDs   = domainworkitem.ValidateRecordCommentMentionIDs
	ProjectRoleDefaultKeyLimits       = domainworkitem.ProjectRoleDefaultKeyLimits
	ClearProjectRoleDefaultMemberTx   = domainworkitem.ClearProjectRoleDefaultMemberTx
	PersistRecordNumberSeriesTx       = domainworkitem.PersistRecordNumberSeriesTx
	ClearInactiveMemberAssignmentsTx  = domainworkitem.ClearInactiveMemberAssignmentsTx
	ClearMemberRecordRolesTx          = domainworkitem.ClearMemberRecordRolesTx
	ClearMemberNodeAssigneesTx        = domainworkitem.ClearMemberNodeAssigneesTx
	InvalidateMemberNodeVotesTx       = domainworkitem.InvalidateMemberNodeVotesTx
)

// New constructs a workitem Service backed by conn with domain/search comment indexing wired.
func New(conn *sql.DB, opts ...Option) *Service {
	tx := platformdb.NewTxManager(conn)
	all := make([]Option, 0, len(opts)+2)
	all = append(all, domainworkitem.WithSearchWriter(domainsearch.Writer()), domainworkitem.WithRecordCreation(workitemcreate.New(tx)))
	all = append(all, opts...)
	return domainworkitem.NewService(tx, RecordWrites(), all...)
}

// RecordWrites connects the production date projection and node start writers.
func RecordWrites() domainworkitem.RecordWriteCollaborators {
	return domainworkitem.RecordWriteCollaborators{
		AutomationDates: automation.Writer(),
		NodeStarts:      planning.NodeStartWriter(),
	}
}

// DomainWriter returns the workitem domain's transaction-bound write contracts.
func DomainWriter() Writer {
	return domainworkitem.Writer(RecordWrites())
}

// ProjectRoleDefaultCollaborator returns the definition publication collaborator backed by domain/workitem.
func ProjectRoleDefaultCollaborator() configmodel.ProjectRoleDefaultCollaborator {
	return domainworkitem.ProjectRoleDefaultCollaborator()
}

// ActorFromCredentials constructs a workitem Actor from test credentials.
func ActorFromCredentials(tenantID, memberID, appID, installationID, requestID string, bearer authz.InstallationBearer) Actor {
	if appID != "" || installationID != "" {
		if appID == "" {
			appID = "test-application"
		}
		if installationID == "" {
			installationID = "test-installation"
		}
		subject, err := authz.NewInstallationSubject(tenantID, appID, installationID)
		if err == nil {
			return Actor{Subject: subject, Bearer: bearer, RequestID: requestID}
		}
		return Actor{Bearer: bearer, RequestID: requestID}
	}
	subject, err := authz.NewMemberSubject(tenantID, memberID)
	if err == nil {
		return Actor{Subject: subject, RequestID: requestID}
	}
	return Actor{RequestID: requestID}
}

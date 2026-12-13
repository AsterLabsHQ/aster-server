// Package workitemfixture connects integration tests to the extracted workitem domain.
package workitemfixture

import (
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	searchdata "github.com/AsterLabsHQ/aster-server/internal/data/search"
	configmodeltx "github.com/AsterLabsHQ/aster-server/internal/data/tx/configmodel"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

const (
	MaxRecordCommentBodyBytes   = workitembiz.MaxRecordCommentBodyBytes
	MaxRecordCommentMentions    = workitembiz.MaxRecordCommentMentions
	MaxRelatedViewAttachTargets = workitembiz.MaxRelatedViewAttachTargets
)

type (
	Service                                = workitemdata.Service
	Actor                                  = workitembiz.Actor
	Option                                 = workitemdata.Option
	RecordPageQuery                        = workitembiz.RecordPageQuery
	Member                                 = workitemdata.Member
	RecordComment                          = workitembiz.RecordComment
	RecordCommentPage                      = workitembiz.RecordCommentPage
	CreateRecordCommentInput               = workitembiz.CreateRecordCommentInput
	UpdateRecordCommentInput               = workitembiz.UpdateRecordCommentInput
	RecordCommentMentionEventData          = workitemdata.RecordCommentMentionEventData
	RecordFollower                         = workitembiz.RecordFollower
	RecordFollowerPage                     = workitembiz.RecordFollowerPage
	FollowedRecordQuery                    = workitembiz.FollowedRecordQuery
	FollowedRecord                         = workitembiz.FollowedRecord
	FollowedRecordPage                     = workitembiz.FollowedRecordPage
	WorkItemAttachment                     = workitembiz.WorkItemAttachment
	ProjectRoleDefaultBinding              = workitembiz.ProjectRoleDefaultBinding
	ProjectRoleDefaultBindings             = workitembiz.ProjectRoleDefaultBindings
	ReplaceProjectRoleDefaultBindingsInput = workitembiz.ReplaceProjectRoleDefaultBindingsInput
	ProjectEventResource                   = workitemdata.ProjectEventResource
	ProjectEventWriter                     = workitemdata.ProjectEventWriter
	ProjectEventWriterFunc                 = workitemdata.ProjectEventWriterFunc
	ProjectEventWriterWithChanges          = workitemtx.ProjectEventWriterWithChanges
	PlanningHooks                          = workitemdata.PlanningHooks
	WorkItemRevision                       = workitembiz.WorkItemRevision
	Link                                   = workitembiz.Link
	CreateLinkInput                        = workitembiz.CreateLinkInput
	CreateRecordInitialLink                = workitemdata.CreateRecordInitialLink
	RecordFormWorkflow                     = workitemdata.RecordFormWorkflow
	ReplaceLinkInput                       = workitembiz.ReplaceLinkInput
	RecordLinkEndpoint                     = workitembiz.RecordLinkEndpoint
	RecordLinkViewColumn                   = workitemdata.RecordLinkViewColumn
	RecordLinkViewField                    = workitemdata.RecordLinkViewField
	RecordLinkQueryInput                   = workitembiz.RecordLinkQueryInput
	RecordLinkItem                         = workitembiz.RecordLinkItem
	RecordLinkPage                         = workitembiz.RecordLinkPage
	RecordLinkCandidateQuery               = workitembiz.RecordLinkCandidateQuery
	RecordLinkCandidate                    = workitemdata.RecordLinkCandidate
	RecordLinkCandidatePage                = workitembiz.RecordLinkCandidatePage
	RecordLinkViewAttachGuard              = workitembiz.RecordLinkViewAttachGuard
	CreateRecordLinkFromViewInput          = workitembiz.CreateRecordLinkFromViewInput
	RecordLinkViewCreateOptions            = workitembiz.RecordLinkViewCreateOptions
	RelatedViewAttachTarget                = workitembiz.RelatedViewAttachTarget
	RelatedViewAttachPreview               = workitembiz.RelatedViewAttachPreview
	RelatedViewAttachPreviewItem           = workitemdata.RelatedViewAttachPreviewItem
	RelatedViewFieldAdjustment             = workitemdata.RelatedViewFieldAdjustment
	RecordQueryFilter                      = workitemdata.RecordQueryFilter
	RecordRelatedViewOperations            = workitemdata.RecordRelatedViewOperations
	RecordRelatedViewSettings              = workitemdata.RecordRelatedViewSettings
	RecordRelatedViewColumn                = workitemdata.RecordRelatedViewColumn
	RecordRelatedViewItem                  = workitemdata.RecordRelatedViewItem
	RecordRelatedViewPage                  = workitembiz.RecordRelatedViewPage
	RecordRelatedViewQuery                 = workitembiz.RecordRelatedViewQuery
	RecordTreeQuery                        = workitemdata.RecordTreeQuery
	RecordTreePage                         = workitemdata.RecordTreePage
	RecordTreeRow                          = workitemdata.RecordTreeRow
	WorkItemQuerySnapshot                  = workitemdata.WorkItemQuerySnapshot
	RecordValuesUpdateInput                = workitemdata.RecordValuesUpdateInput
	DetailTreeQueryInput                   = workitemdata.DetailTreeQueryInput
	LinkCollaborators                      = workitemdata.LinkCollaborators
	Schedule                               = workitemdata.Schedule
	RecordHierarchyParent                  = workitemdata.RecordHierarchyParent
	CreatedTaskTemplateApplication         = workitemdata.CreatedTaskTemplateApplication
	Record                                 = workitembiz.Record
	WorkItemSnapshot                       = workitembiz.WorkItemSnapshot
	Workspace                              = workitembiz.Workspace
	MyWorkQuery                            = workitembiz.MyWorkQuery
	MyWorkItem                             = workitembiz.MyWorkItem
	MyWorkPage                             = workitembiz.MyWorkPage
	ProjectRecordSchema                    = workitembiz.ProjectRecordSchema
	RecordSchemaType                       = workitemdata.RecordSchemaType
	RecordSchemaWorkflow                   = workitemdata.RecordSchemaWorkflow
	RecordForm                             = workitembiz.RecordForm
	RecordBusinessLineCreateForm           = workitemdata.RecordBusinessLineCreateForm
	RecordFormField                        = workitemdata.RecordFormField
	RecordFormCrossSpaceField              = workitemdata.RecordFormCrossSpaceField
	RecordRoleAppearanceOption             = workitemdata.RecordRoleAppearanceOption
	RecordDetailLayout                     = workitemdata.RecordDetailLayout
	RecordDetailTab                        = workitemdata.RecordDetailTab
	RecordDetailRelatedView                = workitemdata.RecordDetailRelatedView
	RecordDetailRelatedViewSource          = workitemdata.RecordDetailRelatedViewSource
	RecordDetailRelatedViewColumn          = workitemdata.RecordDetailRelatedViewColumn
	RecordRollups                          = workitembiz.RecordRollups
	RecordRollupItem                       = workitemdata.RecordRollupItem
	ArchivedRecordPage                     = workitembiz.ArchivedRecordPage
	RecordHistoryChange                    = workitemdata.RecordHistoryChange
	RecordHistoryActor                     = workitemdata.RecordHistoryActor
	RecordHistoryEntry                     = workitembiz.RecordHistoryEntry
	RecordHistoryPage                      = workitembiz.RecordHistoryPage
	CreateWorkItemInput                    = workitembiz.CreateWorkItemInput
	CreateRecordTaskTemplateInput          = workitemdata.CreateRecordTaskTemplateInput
	TaskTemplateItemAssignments            = workitemdata.TaskTemplateItemAssignments
	UpdateWorkItemInput                    = workitembiz.UpdateWorkItemInput
	UpdateRecordTxInput                    = workitemtx.UpdateRecordTxInput
	RecordRecycleBinEntry                  = workitembiz.RecordRecycleBinEntry
	RecordRecycleBinPage                   = workitembiz.RecordRecycleBinPage
	WorkItemBatchItem                      = workitemdata.WorkItemBatchItem
	WorkItemBatchResult                    = workitembiz.WorkItemBatchResult
	RecordBatchUpdateInput                 = workitembiz.RecordBatchUpdateInput
	RecordBatchUpdatePreview               = workitembiz.RecordBatchUpdatePreview
	RecordBatchUpdatePreviewItem           = workitemdata.RecordBatchUpdatePreviewItem
	RecordBatchTransitionInput             = workitembiz.RecordBatchTransitionInput
	RecordBatchTransitionItem              = workitemdata.RecordBatchTransitionItem
	RecordBatchLifecycleInput              = workitembiz.RecordBatchLifecycleInput
	RecordBatchLifecyclePreview            = workitembiz.RecordBatchLifecyclePreview
	RecordBatchLifecyclePreviewItem        = workitemdata.RecordBatchLifecyclePreviewItem
	RecordBatchLifecycleResult             = workitembiz.RecordBatchLifecycleResult
	RecordNodeActionInput                  = workitembiz.RecordNodeActionInput
	RecordBatchNodeActionInput             = workitembiz.RecordBatchNodeActionInput
	RecordBatchNodeActionItem              = workitemdata.RecordBatchNodeActionItem
	RecordNodeIntentReceipt                = workitembiz.RecordNodeIntentReceipt
	RecordNodeFlow                         = workitembiz.RecordNodeFlow
	RecordNodeRevision                     = workitemdata.RecordNodeRevision
	SetRecordNodeAssigneesInput            = workitembiz.SetRecordNodeAssigneesInput
	RecordWorkflowMigrationInput           = workitembiz.RecordWorkflowMigrationInput
	RecordWorkflowMigrationPreview         = workitembiz.RecordWorkflowMigrationPreview
	RecordWorkflowMigrationResult          = workitembiz.RecordWorkflowMigrationResult
	RecordWorkflowMigrationOutcome         = workitembiz.RecordWorkflowMigrationOutcome
	NotificationIntentReader               = workitemtx.NotificationIntentReader
	CrossSpaceEventAudit                   = workitemtx.CrossSpaceEventAudit
	Writer                                 = workitemtx.Writer
	NativeNodeFixture                      = workitemdata.NativeNodeFixture
)

var (
	AuthorizeWorkTimeRecordReadTx     = workitemdata.AuthorizeWorkTimeRecordReadTx
	AuthorizeWorkTimeSummaryReadTx    = workitemdata.AuthorizeWorkTimeSummaryReadTx
	AuthorizeWorkTimeWriteTx          = workitemdata.AuthorizeWorkTimeWriteTx
	LookupWorkTimeIdempotencyTx       = workitemdata.LookupWorkTimeIdempotencyTx
	SaveWorkTimeIdempotencyTx         = workitemdata.SaveWorkTimeIdempotencyTx
	AuthorizeRecordNodePersonalPlanTx = workitemdata.AuthorizeRecordNodePersonalPlanTx
	NewNativeNodeFixture              = workitemdata.NewNativeNodeFixture
	WithSearchWriter                  = workitemdata.WithSearchWriter
	WithRecordFlowWriter              = workitemdata.WithRecordFlowWriter
	WithReviewWriter                  = workitemdata.WithReviewWriter
	WithCrossSpaceHooks               = workitemdata.WithCrossSpaceHooks
	WithPlanningHooks                 = workitemdata.WithPlanningHooks
	WithProjectEvents                 = workitemdata.WithProjectEvents
	WithLinkCollaborators             = workitemdata.WithLinkCollaborators
	WithNotificationIntentReader      = workitemdata.WithNotificationIntentReader
	WithNotificationWriter            = workitemdata.WithNotificationWriter
	ValidRecordCommentID              = workitembiz.ValidRecordCommentID
	ValidWorkItemID                   = workitembiz.ValidWorkItemID
	ValidateRecordCommentMentionIDs   = workitembiz.ValidateRecordCommentMentionIDs
	ProjectRoleDefaultKeyLimits       = workitemdata.ProjectRoleDefaultKeyLimits
	ClearProjectRoleDefaultMemberTx   = workitemdata.ClearProjectRoleDefaultMemberTx
	PersistRecordNumberSeriesTx       = workitemdata.PersistRecordNumberSeriesTx
	ClearInactiveMemberAssignmentsTx  = workitemdata.ClearInactiveMemberAssignmentsTx
	ClearMemberRecordRolesTx          = workitemdata.ClearMemberRecordRolesTx
	ClearMemberNodeAssigneesTx        = workitemdata.ClearMemberNodeAssigneesTx
	InvalidateMemberNodeVotesTx       = workitemdata.InvalidateMemberNodeVotesTx
)

// New constructs a workitem Service backed by conn with domain/search comment indexing wired.
func New(conn *sql.DB, opts ...Option) *Service {
	tx := platformdb.NewTxManager(conn)
	all := make([]Option, 0, len(opts)+2)
	all = append(all, workitemdata.WithSearchWriter(searchdata.Writer()), workitemdata.WithRecordCreation(&workitembiz.CreationUsecase{}))
	all = append(all, opts...)
	return workitemdata.NewService(tx, RecordWrites(), all...)
}

// RecordWrites connects the production date projection and node start writers.
func RecordWrites() workitemdata.RecordWriteCollaborators {
	return workitemdata.RecordWriteCollaborators{
		AutomationDates: automation.Writer(),
		NodeStarts:      planning.NodeStartWriter(),
	}
}

// DomainWriter returns the workitem domain's transaction-bound write contracts.
func DomainWriter() Writer {
	return workitemdata.Writer(RecordWrites())
}

// ProjectRoleDefaultCollaborator returns the definition publication collaborator backed by domain/workitem.
func ProjectRoleDefaultCollaborator() configmodeltx.ProjectRoleDefaultCollaborator {
	return workitemdata.ProjectRoleDefaultCollaborator()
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

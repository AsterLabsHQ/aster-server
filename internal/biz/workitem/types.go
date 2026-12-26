package workitem

import (
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const (
	MaxRecordCommentBodyBytes   = workitemmodel.MaxRecordCommentBodyBytes
	MaxRecordCommentMentions    = workitemmodel.MaxRecordCommentMentions
	MaxRecordCommentFiles       = workitemmodel.MaxRecordCommentFiles
	MaxRelatedViewAttachTargets = workitemmodel.MaxRelatedViewAttachTargets
	MaxRecordPresetsPerProject  = workitemmodel.MaxRecordPresetsPerProject
	MaxRecordPresetNameRunes    = workitemmodel.MaxRecordPresetNameRunes
	MaxRecordPresetDescRunes    = workitemmodel.MaxRecordPresetDescRunes
)

type (
	Actor                                  = workitemmodel.Actor
	AgentRun                               = workitemmodel.AgentRun
	AgentUpdateInput                       = workitemmodel.AgentUpdateInput
	RecordPageQuery                        = workitemmodel.RecordPageQuery
	RecordComment                          = workitemmodel.RecordComment
	RecordCommentQuery                     = workitemmodel.RecordCommentQuery
	RecordCommentFile                      = workitemmodel.RecordCommentFile
	RecordCommentReaction                  = workitemmodel.RecordCommentReaction
	RecordCommentPage                      = workitemmodel.RecordCommentPage
	CreateRecordCommentInput               = workitemmodel.CreateRecordCommentInput
	UpdateRecordCommentInput               = workitemmodel.UpdateRecordCommentInput
	RecordFollower                         = workitemmodel.RecordFollower
	RecordFollowerPage                     = workitemmodel.RecordFollowerPage
	FollowedRecordQuery                    = workitemmodel.FollowedRecordQuery
	FollowedRecord                         = workitemmodel.FollowedRecord
	FollowedRecordPage                     = workitemmodel.FollowedRecordPage
	WorkItemAttachment                     = workitemmodel.WorkItemAttachment
	ProjectRoleDefaultBinding              = workitemmodel.ProjectRoleDefaultBinding
	ProjectRoleDefaultBindings             = workitemmodel.ProjectRoleDefaultBindings
	ReplaceProjectRoleDefaultBindingsInput = workitemmodel.ReplaceProjectRoleDefaultBindingsInput
	WorkItemRevision                       = workitemmodel.WorkItemRevision
	Link                                   = workitemmodel.Link
	CreateLinkInput                        = workitemmodel.CreateLinkInput
	ReplaceLinkInput                       = workitemmodel.ReplaceLinkInput
	RecordLinkEndpoint                     = workitemmodel.RecordLinkEndpoint
	RecordLinkQueryInput                   = workitemmodel.RecordLinkQueryInput
	RecordLinkItem                         = workitemmodel.RecordLinkItem
	RecordLinkPage                         = workitemmodel.RecordLinkPage
	RecordLinkCandidateQuery               = workitemmodel.RecordLinkCandidateQuery
	RecordLinkCandidatePage                = workitemmodel.RecordLinkCandidatePage
	RecordLinkViewAttachGuard              = workitemmodel.RecordLinkViewAttachGuard
	CreateRecordLinkFromViewInput          = workitemmodel.CreateRecordLinkFromViewInput
	RecordLinkViewCreateOptions            = workitemmodel.RecordLinkViewCreateOptions
	RelatedViewAttachTarget                = workitemmodel.RelatedViewAttachTarget
	RelatedViewAttachPreview               = workitemmodel.RelatedViewAttachPreview
	RecordRelatedViewPage                  = workitemmodel.RecordRelatedViewPage
	RecordRelatedViewQuery                 = workitemmodel.RecordRelatedViewQuery
	Record                                 = workitemmodel.Record
	RecordTermination                      = workitemmodel.RecordTermination
	RecordFreeze                           = workitemmodel.RecordFreeze
	RecordMoveReference                    = workitemmodel.RecordMoveReference
	WorkItemSnapshot                       = workitemmodel.WorkItemSnapshot
	Workspace                              = workitemmodel.Workspace
	MyWorkQuery                            = workitemmodel.MyWorkQuery
	MyWorkItem                             = workitemmodel.MyWorkItem
	MyWorkReason                           = workitemmodel.MyWorkReason
	MyWorkDueDate                          = workitemmodel.MyWorkDueDate
	MyWorkPage                             = workitemmodel.MyWorkPage
	ProjectRecordSchema                    = workitemmodel.ProjectRecordSchema
	RecordForm                             = workitemmodel.RecordForm
	RecordRollups                          = workitemmodel.RecordRollups
	ArchivedRecordPage                     = workitemmodel.ArchivedRecordPage
	RecordHistoryEntry                     = workitemmodel.RecordHistoryEntry
	RecordHistoryPage                      = workitemmodel.RecordHistoryPage
	RecordHistoryQueryInput                = workitemmodel.RecordHistoryQueryInput
	RecordHistoryQueryEntry                = workitemmodel.RecordHistoryQueryEntry
	RecordHistoryQueryPage                 = workitemmodel.RecordHistoryQueryPage
	ProjectSprintQuery                     = workitemmodel.ProjectSprintQuery
	SprintSummary                          = workitemmodel.SprintSummary
	ProjectSprintPage                      = workitemmodel.ProjectSprintPage
	SprintScopeTotals                      = workitemmodel.SprintScopeTotals
	SprintReportItem                       = workitemmodel.SprintReportItem
	SprintReport                           = workitemmodel.SprintReport
	RecordPresetSummary                    = workitemmodel.RecordPresetSummary
	RecordPreset                           = workitemmodel.RecordPreset
	RecordPresetListQuery                  = workitemmodel.RecordPresetListQuery
	RecordPresetPage                       = workitemmodel.RecordPresetPage
)

var (
	ValidRecordCommentID            = workitemmodel.ValidRecordCommentID
	ValidWorkItemID                 = workitemmodel.ValidWorkItemID
	ParseCompoundGroupCells         = workitemmodel.ParseCompoundGroupCells
	ValidateRecordCommentMentionIDs = workitemmodel.ValidateRecordCommentMentionIDs
	ValidateRecordCommentFileIDs    = workitemmodel.ValidateRecordCommentFileIDs
)

var ConfigIdentifier = validate.ConfigIdentifierPattern

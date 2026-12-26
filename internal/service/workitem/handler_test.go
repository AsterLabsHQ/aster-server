package workitem

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/filestore"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

type stubService struct {
	workitembiz.Repo
	commentsPage      workitembiz.RecordCommentPage
	comment           workitembiz.RecordComment
	followers         workitembiz.RecordFollowerPage
	followed          workitembiz.FollowedRecordPage
	attachment        workitembiz.WorkItemAttachment
	bindings          workitembiz.ProjectRoleDefaultBindings
	linkPage          workitembiz.RecordLinkPage
	link              workitembiz.Link
	candidatePage     workitembiz.RecordLinkCandidatePage
	createOptions     workitembiz.RecordLinkViewCreateOptions
	attachPreview     workitembiz.RelatedViewAttachPreview
	relatedPage       workitembiz.RecordRelatedViewPage
	myWorkPage        workitembiz.MyWorkPage
	workspace         workitembiz.Workspace
	record            workitembiz.Record
	copyResult        workitembiz.CopyWorkItemResult
	typeChangePreview workitembiz.RecordTypeChangePreview
	movePreview       workitembiz.RecordMovePreview
	schema            workitembiz.ProjectRecordSchema
	form              workitembiz.RecordForm
	rollups           workitembiz.RecordRollups
	archivedPage      workitembiz.ArchivedRecordPage
	historyPage       workitembiz.RecordHistoryPage
	historyQueryPage  workitembiz.RecordHistoryQueryPage
	sprintPage        workitembiz.ProjectSprintPage
	sprintReport      workitembiz.SprintReport
	moveSprintResult  workitembiz.MoveSprintItemsResult
	presetPage        workitembiz.RecordPresetPage
	preset            workitembiz.RecordPreset
	err               error

	lastProjectID         string
	lastRecordID          string
	lastTypeID            string
	lastPresetID          string
	lastSprintQuery       workitembiz.ProjectSprintQuery
	lastMoveSprintInput   workitembiz.MoveSprintItemsInput
	lastPresetListQuery   workitembiz.RecordPresetListQuery
	lastCreatePresetInput workitembiz.CreateRecordPresetInput
	lastUpdatePresetInput workitembiz.UpdateRecordPresetInput
	lastMyWorkQuery       workitembiz.MyWorkQuery
	lastPageQuery         workitembiz.RecordPageQuery
	lastCommentID         string
	lastMemberID          string
	lastFollowing         bool
	lastIdempotency       string
	lastDeleteRev         int64
	lastDownloadID        string
	lastReplaceInput      workitembiz.ReplaceProjectRoleDefaultBindingsInput
	lastLinkQuery         workitembiz.RecordLinkQueryInput
	lastLink              workitembiz.Link
	lastTerminateInput    workitembiz.TerminateRecordInput
	lastResumeInput       workitembiz.ResumeRecordInput
	lastFreezeInput       workitembiz.FreezeRecordInput
	lastUnfreezeInput     workitembiz.UnfreezeRecordInput
	lastReplaceRel        string
	lastReplaceLink       workitembiz.ReplaceLinkInput
	lastCandQuery         workitembiz.RecordLinkCandidateQuery
	lastViewID            string
	lastSourceID          string
	lastAttachGuard       workitembiz.RecordLinkViewAttachGuard
	lastAttachIDs         []string
	lastPreviewHash       string
	lastViewLinkInput     workitembiz.CreateRecordLinkFromViewInput
	lastRelatedQuery      workitembiz.RecordRelatedViewQuery
	lastCopyInput         workitembiz.CopyWorkItemInput
	lastTypeChangeInput   workitembiz.RecordTypeChangeInput
	lastMoveInput         workitembiz.RecordMoveInput
	lastMoveRevision      workitembiz.WorkItemRevision
	lastFieldGroupInput   workitembiz.UpdateRecordFieldGroupInput
	lastHistoryQueryInput workitembiz.RecordHistoryQueryInput
}

func (s *stubService) QueryRecordComments(_ context.Context, _ workitembiz.Actor, projectID, recordID string, _ workitembiz.RecordCommentQuery) (workitembiz.RecordCommentPage, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return s.commentsPage, s.err
}

func (s *stubService) RecordComment(_ context.Context, _ workitembiz.Actor, projectID, recordID, commentID string) (workitembiz.RecordComment, error) {
	s.lastProjectID, s.lastRecordID, s.lastCommentID = projectID, recordID, commentID
	return s.comment, s.err
}

func (s *stubService) CreateRecordComment(_ context.Context, _ workitembiz.Actor, projectID, recordID string, input workitembiz.CreateRecordCommentInput, key string) (workitembiz.RecordComment, error) {
	s.lastProjectID, s.lastRecordID, s.lastIdempotency = projectID, recordID, key
	out := s.comment
	if out.Body == "" {
		out.Body = input.Body
	}
	return out, s.err
}

func (s *stubService) UpdateRecordComment(_ context.Context, _ workitembiz.Actor, projectID, recordID, commentID string, input workitembiz.UpdateRecordCommentInput) (workitembiz.RecordComment, error) {
	s.lastProjectID, s.lastRecordID, s.lastCommentID = projectID, recordID, commentID
	out := s.comment
	if out.Body == "" {
		out.Body = input.Body
	}
	return out, s.err
}

func (s *stubService) DeleteRecordComment(_ context.Context, _ workitembiz.Actor, projectID, recordID, commentID string, revision int64) error {
	s.lastProjectID, s.lastRecordID, s.lastCommentID, s.lastDeleteRev = projectID, recordID, commentID, revision
	return s.err
}

func (s *stubService) RecordFollowers(_ context.Context, _ workitembiz.Actor, projectID, recordID string, _ workitembiz.RecordPageQuery) (workitembiz.RecordFollowerPage, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return s.followers, s.err
}

func (s *stubService) SetRecordFollower(_ context.Context, _ workitembiz.Actor, projectID, recordID, memberID string, following bool) error {
	s.lastProjectID, s.lastRecordID, s.lastMemberID, s.lastFollowing = projectID, recordID, memberID, following
	return s.err
}

func (s *stubService) FollowedRecords(_ context.Context, _ workitembiz.Actor, _ workitembiz.FollowedRecordQuery) (workitembiz.FollowedRecordPage, error) {
	return s.followed, s.err
}

func (s *stubService) DownloadWorkItemAttachment(_ context.Context, _ workitembiz.Actor, projectID, recordID, attachmentID string) (workitembiz.WorkItemAttachmentDownload, error) {
	s.lastProjectID, s.lastRecordID, s.lastDownloadID = projectID, recordID, attachmentID
	return workitembiz.WorkItemAttachmentDownload{Attachment: s.attachment, Download: filestore.SignedRequest{URL: "https://files.example.test/signed"}}, s.err
}

func (s *stubService) ProjectRoleDefaultBindings(_ context.Context, _ workitembiz.Actor, projectID string) (workitembiz.ProjectRoleDefaultBindings, error) {
	s.lastProjectID = projectID
	return s.bindings, s.err
}

func (s *stubService) ReplaceProjectRoleDefaultBindings(_ context.Context, _ workitembiz.Actor, projectID string, input workitembiz.ReplaceProjectRoleDefaultBindingsInput) (workitembiz.ProjectRoleDefaultBindings, error) {
	s.lastProjectID, s.lastReplaceInput = projectID, input
	return s.bindings, s.err
}

func (s *stubService) ListRecordLinks(_ context.Context, _ workitembiz.Actor, projectID, recordID string, input workitembiz.RecordLinkQueryInput) (workitembiz.RecordLinkPage, error) {
	s.lastProjectID, s.lastRecordID, s.lastLinkQuery = projectID, recordID, input
	return s.linkPage, s.err
}

func (s *stubService) CreateLink(_ context.Context, _ workitembiz.Actor, projectID string, input workitembiz.CreateLinkInput) (workitembiz.Link, error) {
	s.lastProjectID, s.lastLink = projectID, input
	if s.link.RelationID != "" {
		return s.link, s.err
	}
	return input, s.err
}

func (s *stubService) DeleteLink(_ context.Context, _ workitembiz.Actor, projectID string, link workitembiz.Link) error {
	s.lastProjectID, s.lastLink = projectID, link
	return s.err
}

func (s *stubService) ReplaceLink(_ context.Context, _ workitembiz.Actor, projectID, relationID string, input workitembiz.ReplaceLinkInput, key string) (workitembiz.Link, error) {
	s.lastProjectID, s.lastReplaceRel, s.lastReplaceLink, s.lastIdempotency = projectID, relationID, input, key
	return workitembiz.Link{RelationID: relationID, SourceID: input.AnchorID, TargetID: input.ReplacementID}, s.err
}

func (s *stubService) ListRecordLinkCandidates(_ context.Context, _ workitembiz.Actor, projectID, recordID string, input workitembiz.RecordLinkCandidateQuery) (workitembiz.RecordLinkCandidatePage, error) {
	s.lastProjectID, s.lastRecordID, s.lastCandQuery = projectID, recordID, input
	return s.candidatePage, s.err
}

func (s *stubService) LocalRelatedViewCreateOptions(_ context.Context, _ workitembiz.Actor, projectID, recordID, viewID, sourceID string) (workitembiz.RecordLinkViewCreateOptions, error) {
	s.lastProjectID, s.lastRecordID, s.lastViewID, s.lastSourceID = projectID, recordID, viewID, sourceID
	return s.createOptions, s.err
}

func (s *stubService) PreviewLocalRelatedViewAttach(_ context.Context, _ workitembiz.Actor, projectID, recordID string, guard workitembiz.RecordLinkViewAttachGuard, ids []string) (workitembiz.RelatedViewAttachPreview, error) {
	s.lastProjectID, s.lastRecordID, s.lastAttachGuard, s.lastAttachIDs = projectID, recordID, guard, ids
	return s.attachPreview, s.err
}

func (s *stubService) ConfirmLocalRelatedViewAttach(_ context.Context, _ workitembiz.Actor, projectID, recordID string, guard workitembiz.RecordLinkViewAttachGuard, ids []string, hash string) ([]workitembiz.Link, error) {
	s.lastProjectID, s.lastRecordID, s.lastAttachGuard, s.lastAttachIDs, s.lastPreviewHash = projectID, recordID, guard, ids, hash
	links := make([]workitembiz.Link, len(ids))
	for i := range links {
		links[i] = workitembiz.Link{RelationID: "rel", SourceID: recordID, TargetID: ids[i]}
	}
	return links, s.err
}

func (s *stubService) CreateRecordLinkFromView(_ context.Context, _ workitembiz.Actor, projectID, anchorID string, input workitembiz.CreateRecordLinkFromViewInput) (workitembiz.Link, error) {
	s.lastProjectID, s.lastRecordID, s.lastViewLinkInput = projectID, anchorID, input
	return workitembiz.Link{RelationID: "rel", SourceID: anchorID, TargetID: input.RecordID}, s.err
}

func (s *stubService) BatchCreateRecordLinksFromView(_ context.Context, _ workitembiz.Actor, projectID, recordID string, guard workitembiz.RecordLinkViewAttachGuard, ids []string) ([]workitembiz.Link, error) {
	s.lastProjectID, s.lastRecordID, s.lastAttachGuard, s.lastAttachIDs = projectID, recordID, guard, ids
	links := make([]workitembiz.Link, len(ids))
	for i := range links {
		links[i] = workitembiz.Link{RelationID: "rel", SourceID: recordID, TargetID: ids[i]}
	}
	return links, s.err
}

func (s *stubService) ReadRecordRelatedView(_ context.Context, _ workitembiz.Actor, projectID, recordID, viewID string, _ workitembiz.RecordPageQuery) (workitembiz.RecordRelatedViewPage, error) {
	s.lastProjectID, s.lastRecordID, s.lastViewID = projectID, recordID, viewID
	return s.relatedPage, s.err
}

func (s *stubService) QueryRecordRelatedView(_ context.Context, _ workitembiz.Actor, projectID, recordID, viewID string, input workitembiz.RecordRelatedViewQuery) (workitembiz.RecordRelatedViewPage, error) {
	s.lastProjectID, s.lastRecordID, s.lastViewID, s.lastRelatedQuery = projectID, recordID, viewID, input
	return s.relatedPage, s.err
}

func (s *stubService) MyWork(_ context.Context, _ workitembiz.Actor, input workitembiz.MyWorkQuery) (workitembiz.MyWorkPage, error) {
	s.lastMyWorkQuery = input
	return s.myWorkPage, s.err
}

func (s *stubService) Workspace(_ context.Context, _ workitembiz.Actor, projectID string) (workitembiz.Workspace, error) {
	s.lastProjectID = projectID
	return s.workspace, s.err
}

func (s *stubService) Record(_ context.Context, _ workitembiz.Actor, projectID, recordID string) (workitembiz.Record, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return s.record, s.err
}

func (s *stubService) ProjectRecordSchema(_ context.Context, _ workitembiz.Actor, projectID string) (workitembiz.ProjectRecordSchema, error) {
	s.lastProjectID = projectID
	return s.schema, s.err
}

func (s *stubService) CreateRecordForm(_ context.Context, _ workitembiz.Actor, projectID, typeID string) (workitembiz.RecordForm, error) {
	s.lastProjectID, s.lastTypeID = projectID, typeID
	return s.form, s.err
}

func (s *stubService) RecordDetailForm(_ context.Context, _ workitembiz.Actor, projectID, recordID string) (workitembiz.RecordForm, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return s.form, s.err
}

func (s *stubService) RecordRollups(_ context.Context, _ workitembiz.Actor, projectID, recordID string) (workitembiz.RecordRollups, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return s.rollups, s.err
}

func (s *stubService) ArchivedRecords(_ context.Context, _ workitembiz.Actor, projectID string, input workitembiz.RecordPageQuery) (workitembiz.ArchivedRecordPage, error) {
	s.lastProjectID, s.lastPageQuery = projectID, input
	return s.archivedPage, s.err
}

func (s *stubService) RecordHistory(_ context.Context, _ workitembiz.Actor, projectID, recordID string, input workitembiz.RecordPageQuery) (workitembiz.RecordHistoryPage, error) {
	s.lastProjectID, s.lastRecordID, s.lastPageQuery = projectID, recordID, input
	return s.historyPage, s.err
}

func (s *stubService) QueryRecordHistory(_ context.Context, _ workitembiz.Actor, projectID string, input workitembiz.RecordHistoryQueryInput) (workitembiz.RecordHistoryQueryPage, error) {
	s.lastProjectID, s.lastHistoryQueryInput = projectID, input
	return s.historyQueryPage, s.err
}

func (s *stubService) CreateWorkItem(_ context.Context, _ workitembiz.Actor, projectID string, _ workitembiz.CreateWorkItemInput, key string) (workitembiz.Record, error) {
	s.lastProjectID, s.lastIdempotency = projectID, key
	return s.record, s.err
}

func (s *stubService) CopyWorkItem(_ context.Context, _ workitembiz.Actor, projectID, recordID string, input workitembiz.CopyWorkItemInput, key string) (workitembiz.CopyWorkItemResult, error) {
	s.lastProjectID, s.lastRecordID, s.lastCopyInput, s.lastIdempotency = projectID, recordID, input, key
	return s.copyResult, s.err
}

func (s *stubService) UpdateWorkItem(_ context.Context, _ workitembiz.Actor, projectID, recordID string, _ workitembiz.UpdateWorkItemInput) (workitembiz.Record, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return s.record, s.err
}

func (s *stubService) UpdateRecordFieldGroup(_ context.Context, _ workitembiz.Actor, projectID, recordID string, input workitembiz.UpdateRecordFieldGroupInput) (workitembiz.Record, error) {
	s.lastProjectID, s.lastRecordID, s.lastFieldGroupInput = projectID, recordID, input
	return s.record, s.err
}

func (s *stubService) SetRecordArchived(_ context.Context, _ workitembiz.Actor, projectID, recordID string, _ workitembiz.WorkItemRevision, _ bool) (workitembiz.Record, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return s.record, s.err
}

func (s *stubService) TerminateRecord(_ context.Context, _ workitembiz.Actor, projectID, recordID string, input workitembiz.TerminateRecordInput) (workitembiz.Record, error) {
	s.lastProjectID, s.lastRecordID, s.lastTerminateInput = projectID, recordID, input
	return s.record, s.err
}

func (s *stubService) ResumeRecord(_ context.Context, _ workitembiz.Actor, projectID, recordID string, input workitembiz.ResumeRecordInput) (workitembiz.Record, error) {
	s.lastProjectID, s.lastRecordID, s.lastResumeInput = projectID, recordID, input
	return s.record, s.err
}

func (s *stubService) FreezeRecord(_ context.Context, _ workitembiz.Actor, projectID, recordID string, input workitembiz.FreezeRecordInput) (workitembiz.Record, error) {
	s.lastProjectID, s.lastRecordID, s.lastFreezeInput = projectID, recordID, input
	return s.record, s.err
}

func (s *stubService) UnfreezeRecord(_ context.Context, _ workitembiz.Actor, projectID, recordID string, input workitembiz.UnfreezeRecordInput) (workitembiz.Record, error) {
	s.lastProjectID, s.lastRecordID, s.lastUnfreezeInput = projectID, recordID, input
	return s.record, s.err
}

func (s *stubService) DeleteRecord(_ context.Context, _ workitembiz.Actor, projectID, recordID string, _ workitembiz.WorkItemRevision) error {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return s.err
}

func (s *stubService) RecordRecycleBin(_ context.Context, _ workitembiz.Actor, projectID string, input workitembiz.RecordPageQuery) (workitembiz.RecordRecycleBinPage, error) {
	s.lastProjectID, s.lastPageQuery = projectID, input
	return workitembiz.RecordRecycleBinPage{}, s.err
}

func (s *stubService) RestoreRecordFromRecycleBin(_ context.Context, _ workitembiz.Actor, projectID, recordID string, rev workitembiz.WorkItemRevision) (workitembiz.RecordRecycleBinEntry, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return workitembiz.RecordRecycleBinEntry{ID: recordID, Revision: rev}, s.err
}

func (s *stubService) PreviewRecordBatchUpdate(_ context.Context, _ workitembiz.Actor, projectID string, _ workitembiz.RecordBatchUpdateInput) (workitembiz.RecordBatchUpdatePreview, error) {
	s.lastProjectID = projectID
	return workitembiz.RecordBatchUpdatePreview{CanApply: true}, s.err
}

func (s *stubService) ApplyRecordBatchUpdate(_ context.Context, _ workitembiz.Actor, projectID string, input workitembiz.RecordBatchUpdateInput) (workitembiz.WorkItemBatchResult, error) {
	s.lastProjectID, s.lastIdempotency = projectID, input.IdempotencyKey
	return workitembiz.WorkItemBatchResult{ConfigRevision: input.ExpectedConfigRevision}, s.err
}

func (s *stubService) PreviewRecordBatchTransition(_ context.Context, _ workitembiz.Actor, projectID string, _ workitembiz.RecordBatchTransitionInput) (workitembiz.RecordBatchUpdatePreview, error) {
	s.lastProjectID = projectID
	return workitembiz.RecordBatchUpdatePreview{CanApply: true}, s.err
}

func (s *stubService) RecordCapabilities(_ context.Context, _ workitembiz.Actor, projectID string, recordIDs []string) (workitembiz.RecordCapabilities, error) {
	s.lastProjectID = projectID
	return workitembiz.RecordCapabilities{ConfigRevision: 1, Items: make([]workitembiz.RecordCapabilityItem, len(recordIDs))}, s.err
}

func (s *stubService) RecordAttachments(_ context.Context, _ workitembiz.Actor, projectID string, _ []string) ([]workitembiz.RecordAttachments, error) {
	s.lastProjectID = projectID
	return []workitembiz.RecordAttachments{}, s.err
}

func (s *stubService) RecordTransitionTargets(_ context.Context, _ workitembiz.Actor, projectID string, recordIDs []string) (workitembiz.RecordTransitionTargets, error) {
	s.lastProjectID = projectID
	return workitembiz.RecordTransitionTargets{ConfigRevision: 1, Items: make([]workitembiz.RecordTransitionTargetItem, len(recordIDs))}, s.err
}

func (s *stubService) RankRecords(_ context.Context, _ workitembiz.Actor, projectID string, _ workitembiz.RecordRankInput) error {
	s.lastProjectID = projectID
	return s.err
}

func (s *stubService) ApplyRecordBatchTransition(_ context.Context, _ workitembiz.Actor, projectID string, input workitembiz.RecordBatchTransitionInput) (workitembiz.WorkItemBatchResult, error) {
	s.lastProjectID, s.lastIdempotency = projectID, input.IdempotencyKey
	return workitembiz.WorkItemBatchResult{ConfigRevision: input.ExpectedConfigRevision}, s.err
}

func (s *stubService) PreviewRecordBatchLifecycle(_ context.Context, _ workitembiz.Actor, projectID string, input workitembiz.RecordBatchLifecycleInput) (workitembiz.RecordBatchLifecyclePreview, error) {
	s.lastProjectID = projectID
	return workitembiz.RecordBatchLifecyclePreview{Action: input.Action, CanApply: true}, s.err
}

func (s *stubService) ApplyRecordBatchLifecycle(_ context.Context, _ workitembiz.Actor, projectID string, input workitembiz.RecordBatchLifecycleInput) (workitembiz.RecordBatchLifecycleResult, error) {
	s.lastProjectID, s.lastIdempotency = projectID, input.IdempotencyKey
	return workitembiz.RecordBatchLifecycleResult{Action: input.Action, ConfigRevision: input.ExpectedConfigRevision}, s.err
}

func (s *stubService) PreviewRecordNodeIntentBatch(_ context.Context, _ workitembiz.Actor, projectID string, _ workitembiz.RecordBatchNodeActionInput) (workitembiz.RecordBatchUpdatePreview, error) {
	s.lastProjectID = projectID
	return workitembiz.RecordBatchUpdatePreview{CanApply: true}, s.err
}

func (s *stubService) EnqueueRecordNodeIntentBatch(_ context.Context, _ workitembiz.Actor, projectID string, input workitembiz.RecordBatchNodeActionInput) (workitembiz.RecordNodeIntentReceipt, error) {
	s.lastProjectID, s.lastIdempotency = projectID, input.IdempotencyKey
	return workitembiz.RecordNodeIntentReceipt{ID: "intent-batch"}, s.err
}

func (s *stubService) RecordNodeSubmissionFlow(_ context.Context, _ workitembiz.Actor, projectID, recordID string) (workitembiz.RecordNodeFlow, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return workitembiz.RecordNodeFlow{}, s.err
}

func (s *stubService) EnqueueRecordNodeIntent(_ context.Context, _ workitembiz.Actor, projectID, recordID, _, key string, _ workitembiz.RecordNodeActionInput) (workitembiz.RecordNodeIntentReceipt, error) {
	s.lastProjectID, s.lastRecordID, s.lastIdempotency = projectID, recordID, key
	return workitembiz.RecordNodeIntentReceipt{ID: "intent-1"}, s.err
}

func (s *stubService) EnqueueRecordNodeNotificationIntent(_ context.Context, _ workitembiz.Actor, projectID, recordID, _, key, _ string, _ workitembiz.RecordNodeActionInput) (workitembiz.RecordNodeIntentReceipt, error) {
	s.lastProjectID, s.lastRecordID, s.lastIdempotency = projectID, recordID, key
	return workitembiz.RecordNodeIntentReceipt{ID: "intent-notif"}, s.err
}

func (s *stubService) WithdrawRecordNodeIntent(_ context.Context, _ workitembiz.Actor, projectID, id string) (workitembiz.RecordNodeIntentReceipt, error) {
	s.lastProjectID = projectID
	return workitembiz.RecordNodeIntentReceipt{ID: id}, s.err
}

func (s *stubService) SetRecordNodeAssignees(_ context.Context, _ workitembiz.Actor, projectID, recordID, _ string, _ workitembiz.SetRecordNodeAssigneesInput) (workitembiz.RecordNodeFlow, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return workitembiz.RecordNodeFlow{}, s.err
}

func (s *stubService) PreviewRecordWorkflowMigration(_ context.Context, _ workitembiz.Actor, projectID string, _ workitembiz.RecordWorkflowMigrationInput) (workitembiz.RecordWorkflowMigrationPreview, error) {
	s.lastProjectID = projectID
	return workitembiz.RecordWorkflowMigrationPreview{CanApply: true}, s.err
}

func (s *stubService) ApplyRecordWorkflowMigration(_ context.Context, _ workitembiz.Actor, projectID string, _ workitembiz.RecordWorkflowMigrationInput, _ string) (workitembiz.RecordWorkflowMigrationResult, error) {
	s.lastProjectID = projectID
	return workitembiz.RecordWorkflowMigrationResult{Items: []workitembiz.Record{s.record}}, s.err
}

func (s *stubService) PreviewRecordTypeChange(_ context.Context, _ workitembiz.Actor, projectID, recordID string, input workitembiz.RecordTypeChangeInput) (workitembiz.RecordTypeChangePreview, error) {
	s.lastProjectID, s.lastRecordID, s.lastTypeChangeInput = projectID, recordID, input
	return s.typeChangePreview, s.err
}

func (s *stubService) ChangeRecordType(_ context.Context, _ workitembiz.Actor, projectID, recordID string, input workitembiz.RecordTypeChangeInput, previewHash string) (workitembiz.Record, error) {
	s.lastProjectID, s.lastRecordID, s.lastTypeChangeInput, s.lastPreviewHash = projectID, recordID, input, previewHash
	return s.record, s.err
}

func (s *stubService) PreviewRecordMove(_ context.Context, _ workitembiz.Actor, projectID, recordID string, input workitembiz.RecordMoveInput) (workitembiz.RecordMovePreview, error) {
	s.lastProjectID, s.lastRecordID, s.lastMoveInput = projectID, recordID, input
	return s.movePreview, s.err
}

func (s *stubService) MoveRecord(_ context.Context, _ workitembiz.Actor, projectID, recordID string, input workitembiz.RecordMoveInput, revision workitembiz.WorkItemRevision, previewHash, idempotencyKey string) (workitembiz.Record, error) {
	s.lastProjectID, s.lastRecordID, s.lastMoveInput, s.lastMoveRevision, s.lastPreviewHash, s.lastIdempotency = projectID, recordID, input, revision, previewHash, idempotencyKey
	return s.record, s.err
}

func (s *stubService) ListProjectSprints(_ context.Context, _ workitembiz.Actor, projectID string, input workitembiz.ProjectSprintQuery) (workitembiz.ProjectSprintPage, error) {
	s.lastProjectID, s.lastSprintQuery = projectID, input
	return s.sprintPage, s.err
}

func (s *stubService) GetSprintReport(_ context.Context, _ workitembiz.Actor, projectID, recordID string) (workitembiz.SprintReport, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return s.sprintReport, s.err
}

func (s *stubService) MoveSprintItems(_ context.Context, _ workitembiz.Actor, projectID, recordID string, input workitembiz.MoveSprintItemsInput) (workitembiz.MoveSprintItemsResult, error) {
	s.lastProjectID, s.lastRecordID, s.lastMoveSprintInput = projectID, recordID, input
	return s.moveSprintResult, s.err
}

func (s *stubService) ListRecordPresets(_ context.Context, _ workitembiz.Actor, projectID string, query workitembiz.RecordPresetListQuery) (workitembiz.RecordPresetPage, error) {
	s.lastProjectID, s.lastPresetListQuery = projectID, query
	return s.presetPage, s.err
}

func (s *stubService) GetRecordPreset(_ context.Context, _ workitembiz.Actor, projectID, presetID string) (workitembiz.RecordPreset, error) {
	s.lastProjectID, s.lastPresetID = projectID, presetID
	return s.preset, s.err
}

func (s *stubService) CreateRecordPreset(_ context.Context, _ workitembiz.Actor, projectID string, input workitembiz.CreateRecordPresetInput) (workitembiz.RecordPreset, error) {
	s.lastProjectID, s.lastCreatePresetInput = projectID, input
	return s.preset, s.err
}

func (s *stubService) UpdateRecordPreset(_ context.Context, _ workitembiz.Actor, projectID, presetID string, input workitembiz.UpdateRecordPresetInput) (workitembiz.RecordPreset, error) {
	s.lastProjectID, s.lastPresetID, s.lastUpdatePresetInput = projectID, presetID, input
	return s.preset, s.err
}

func (s *stubService) DeleteRecordPreset(_ context.Context, _ workitembiz.Actor, projectID, presetID string, revision int64) error {
	s.lastProjectID, s.lastPresetID, s.lastDeleteRev = projectID, presetID, revision
	return s.err
}

type stubCrossSpaceAttach struct {
	preview crossspacemodel.RelatedViewAttachPreview
	links   []crossspacemodel.CrossSpaceRecordLink
	err     error
	called  string
	hash    string
}

func (s *stubCrossSpaceAttach) Preview(_ kratoshttp.Context, _ workitembiz.Actor, _, _ string, _ crossspacemodel.CrossSpaceRelatedViewGuard, _ []crossspacemodel.RelatedViewAttachTarget) (crossspacemodel.RelatedViewAttachPreview, error) {
	s.called = "preview"
	return s.preview, s.err
}

func (s *stubCrossSpaceAttach) Attach(_ kratoshttp.Context, _ workitembiz.Actor, _, _ string, _ crossspacemodel.CrossSpaceRelatedViewGuard, _ []crossspacemodel.RelatedViewAttachTarget, previewHash string) ([]crossspacemodel.CrossSpaceRecordLink, error) {
	s.called, s.hash = "attach", previewHash
	return s.links, s.err
}

func testHooks() Hooks {
	writeErr := func(ctx kratoshttp.Context, status int, code, message string) error {
		return ctx.JSON(status, map[string]string{"code": code, "message": message})
	}
	return Hooks{
		JSONBodyLimit:            1 << 20,
		ConfigJSONBodyLimit:      1 << 20,
		RecordValueJSONBodyLimit: 1 << 20,
		RecordRowsJSONBodyLimit:  1 << 20,
		ReadJSON: func(ctx kratoshttp.Context, limit int64, validate func([]byte) error, target any) bool {
			raw, err := io.ReadAll(io.LimitReader(ctx.Request().Body, limit+1))
			if err != nil {
				_ = writeErr(ctx, http.StatusBadRequest, "invalid_json", "read failed")
				return false
			}
			if validate != nil {
				if err := validate(raw); err != nil {
					_ = writeErr(ctx, http.StatusBadRequest, "invalid_json", err.Error())
					return false
				}
			}
			if err := json.Unmarshal(raw, target); err != nil {
				_ = writeErr(ctx, http.StatusBadRequest, "invalid_json", err.Error())
				return false
			}
			return true
		},
		ValidateObject: func(_ []byte) error { return nil },
		ValidateObjectMembers: func(_ []byte, _ bool, _ func(string, json.RawMessage) error, _ ...string) error {
			return nil
		},
		ValidateObjectProperties:            func(_ []byte, _ ...string) error { return nil },
		ValidateCreateRecordJSON:            func(_ []byte) error { return nil },
		ValidateUpdateRecordJSON:            func(_ []byte) error { return nil },
		ValidateFieldAssignmentsJSON:        func(_ []byte) error { return nil },
		ValidateConfigurationJSON:           func(_ []byte) error { return nil },
		ValidateMappedViewOperationProperty: func(string, json.RawMessage) error { return nil },
		ValidateRecordTreeQueryProperty:     func(string, json.RawMessage) (bool, error) { return false, nil },
		ValidIdentifier:                     func(s string) bool { return s != "" && !strings.Contains(s, " ") },
		ValidIdentifiers: func(ids []string) bool {
			for _, id := range ids {
				if id == "" || strings.Contains(id, " ") {
					return false
				}
			}
			return true
		},
		ValidRoleAssignments:       func(_ map[string][]string) bool { return true },
		ValidRecordPlanPreviewHash: func(h string) bool { return len(h) == 64 },
		LimitRequestBody: func(ctx kratoshttp.Context, maxBytes int64) io.ReadCloser {
			return http.MaxBytesReader(ctx.Response(), ctx.Request().Body, maxBytes)
		},
		RequestHasBody: func(r *http.Request) bool {
			return r.ContentLength > 0
		},
		ReadIdempotencyKey: func(ctx kratoshttp.Context) (string, bool) {
			return ctx.Request().Header.Get("Idempotency-Key"), true
		},
		ReadRecordPage: func(_ kratoshttp.Context) (workitembiz.RecordPageQuery, bool) {
			return workitembiz.RecordPageQuery{}, true
		},
		ReadRecordPageValues: func(_ kratoshttp.Context, values url.Values, _ int) (workitembiz.RecordPageQuery, bool) {
			return workitembiz.RecordPageQuery{Cursor: values.Get("cursor")}, true
		},
		ReadRecycleBinPage: func(_ kratoshttp.Context) (workitembiz.RecordPageQuery, bool) {
			return workitembiz.RecordPageQuery{}, true
		},
		WriteError: writeErr,
		HandleError: func(ctx kratoshttp.Context, _ string, err error) error {
			var domainErr *errs.Error
			if errors.As(err, &domainErr) {
				return writeErr(ctx, domainErr.Status, domainErr.Code, domainErr.Message)
			}
			return writeErr(ctx, http.StatusInternalServerError, "internal_error", err.Error())
		},
	}
}

func testActor(t *testing.T) workitembiz.Actor {
	t.Helper()
	subject, err := authz.NewMemberSubject("tenant-a", "member-a")
	if err != nil {
		t.Fatal(err)
	}
	return workitembiz.Actor{Subject: subject, RequestID: "req-1"}
}

func newTestServer(t *testing.T, svc workitembiz.Repo, actor workitembiz.Actor) *kratoshttp.Server {
	t.Helper()
	srv := kratoshttp.NewServer()
	root := srv.Route("/")
	h := NewHandler(svc, testHooks())
	bind := func(method, path string, fn func(kratoshttp.Context, workitembiz.Actor) error) {
		root.Handle(method, path, func(ctx kratoshttp.Context) error {
			return fn(ctx, actor)
		})
	}
	bind(http.MethodGet, "/api/v1/projects/{projectId}/records/{recordId}/comments", h.RecordComments)
	bind(http.MethodPost, "/api/v1/projects/{projectId}/records/{recordId}/comments", h.CreateRecordComment)
	bind(http.MethodGet, "/api/v1/projects/{projectId}/records/{recordId}/comments/{commentId}", h.RecordComment)
	bind(http.MethodPatch, "/api/v1/projects/{projectId}/records/{recordId}/comments/{commentId}", h.UpdateRecordComment)
	bind(http.MethodDelete, "/api/v1/projects/{projectId}/records/{recordId}/comments/{commentId}", h.DeleteRecordComment)
	bind(http.MethodGet, "/api/v1/projects/{projectId}/records/{recordId}/followers", h.RecordFollowers)
	bind(http.MethodPut, "/api/v1/projects/{projectId}/records/{recordId}/followers/{memberId}", h.FollowRecord)
	bind(http.MethodDelete, "/api/v1/projects/{projectId}/records/{recordId}/followers/{memberId}", h.UnfollowRecord)
	bind(http.MethodGet, "/api/v1/me/followed-records", h.FollowedRecords)
	bind(http.MethodGet, "/api/v1/projects/{projectId}/records/{recordId}/attachments/{attachmentId}", h.DownloadWorkItemAttachment)
	bind(http.MethodGet, "/api/v1/projects/{projectId}/role-default-bindings", h.ProjectRoleDefaultBindings)
	bind(http.MethodPut, "/api/v1/projects/{projectId}/role-default-bindings", h.ReplaceProjectRoleDefaultBindings)
	bind(http.MethodGet, "/api/v1/projects/{projectId}/records/{recordId}/links", h.ListRecordLinks)
	bind(http.MethodPost, "/api/v1/projects/{projectId}/records/{recordId}/links", h.CreateRecordLinkFromView)
	bind(http.MethodGet, "/api/v1/projects/{projectId}/records/{recordId}/link-candidates", h.ListRecordLinkCandidates)
	bind(http.MethodGet, "/api/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}", h.ReadRecordRelatedView)
	bind(http.MethodPost, "/api/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}:query", h.QueryRecordRelatedView)
	bind(http.MethodGet, "/api/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/sources/{viewSourceId}/create-options", h.LocalRelatedViewCreateOptions)
	bind(http.MethodPost, "/api/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/sources/{viewSourceId}:preview-attach", h.PreviewRecordRelatedViewAttach)
	bind(http.MethodPost, "/api/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/sources/{viewSourceId}:attach", h.AttachRecordRelatedViewItems)
	bind(http.MethodPost, "/api/v1/projects/{projectId}/links", h.CreateLink)
	bind(http.MethodPost, "/api/v1/projects/{projectId}/links/{relationId}:replace", h.ReplaceLink)
	bind(http.MethodDelete, "/api/v1/projects/{projectId}/links/{relationId}/{sourceId}/{targetId}", h.DeleteLink)
	bind(http.MethodGet, "/api/v1/projects/{projectId}/sprints", h.ListProjectSprints)
	bind(http.MethodGet, "/api/v1/projects/{projectId}/records/{recordId}/sprint-report", h.GetSprintReport)
	bind(http.MethodPost, "/api/v1/projects/{projectId}/records/{recordId}:move-sprint-items", h.MoveSprintItems)
	bind(http.MethodGet, "/api/v1/projects/{projectId}/record-presets", h.ListRecordPresets)
	bind(http.MethodGet, "/api/v1/projects/{projectId}/record-presets/{presetId}", h.GetRecordPreset)
	bind(http.MethodPost, "/api/v1/projects/{projectId}/record-presets", h.CreateRecordPreset)
	bind(http.MethodPatch, "/api/v1/projects/{projectId}/record-presets/{presetId}", h.UpdateRecordPreset)
	bind(http.MethodDelete, "/api/v1/projects/{projectId}/record-presets/{presetId}", h.DeleteRecordPreset)
	return srv
}

func TestWorkItemHandlerRoutesAndValidation(t *testing.T) {
	actor := testActor(t)
	stub := &stubService{
		comment:    workitembiz.RecordComment{ID: "019b76da-a803-7a87-858d-000000000001", Body: "ok", Revision: 1},
		attachment: workitembiz.WorkItemAttachment{ID: "att-1", FileName: "spec.txt", SizeBytes: 4},
		bindings:   workitembiz.ProjectRoleDefaultBindings{Revision: 1, Keys: []string{"qa"}, Bindings: []workitembiz.ProjectRoleDefaultBinding{}},
	}
	srv := newTestServer(t, stub, actor)

	t.Run("create comment trims body and passes idempotency key", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/records/r1/comments", strings.NewReader(`{"body":"  hello  "}`))
		req.Header.Set("Idempotency-Key", "idem-1")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated || stub.lastProjectID != "p1" || stub.lastRecordID != "r1" || stub.lastIdempotency != "idem-1" {
			t.Fatalf("unexpected response %d body=%s stub=%+v", rec.Code, rec.Body.String(), stub)
		}
	})

	t.Run("follow me resolves actor member id", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/p1/records/r1/followers/me", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent || stub.lastMemberID != actor.MemberID() || !stub.lastFollowing {
			t.Fatalf("unexpected follow response %d member=%q following=%v", rec.Code, stub.lastMemberID, stub.lastFollowing)
		}
	})

	t.Run("download attachment returns a non-cacheable grant", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/p1/records/r1/attachments/att-1", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" ||
			!strings.Contains(rec.Body.String(), "spec.txt") || !strings.Contains(rec.Body.String(), "https://files.example.test/signed") {
			t.Fatalf("unexpected download response %d headers=%v body=%q", rec.Code, rec.Header(), rec.Body.String())
		}
	})

	t.Run("nil service still returns 400 on malformed JSON before 500", func(t *testing.T) {
		nilSrv := newTestServer(t, nil, actor)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/records/r1/comments", strings.NewReader("{bad"))
		rec := httptest.NewRecorder()
		nilSrv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 on malformed JSON with nil service, got %d body=%s", rec.Code, rec.Body.String())
		}
		validReq := httptest.NewRequest(http.MethodGet, "/api/v1/projects/p1/role-default-bindings", nil)
		validRec := httptest.NewRecorder()
		nilSrv.ServeHTTP(validRec, validReq)
		if validRec.Code != http.StatusInternalServerError {
			t.Fatalf("expected 500 on valid request with nil service, got %d", validRec.Code)
		}
	})

	t.Run("role default bindings validates expectedRevision", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/p1/role-default-bindings", strings.NewReader(`{"bindings":[]}`))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 missing expectedRevision, got %d body=%s", rec.Code, rec.Body.String())
		}
		req2 := httptest.NewRequest(http.MethodPut, "/api/v1/projects/p1/role-default-bindings",
			strings.NewReader(`{"expectedRevision":0,"bindings":[{"key":"qa","memberIds":["member-a"]}]}`))
		rec2 := httptest.NewRecorder()
		srv.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusOK || len(stub.lastReplaceInput.Bindings) != 1 || stub.lastReplaceInput.Bindings[0].Key != "qa" {
			t.Fatalf("expected 200 replace bindings, got %d body=%s input=%+v", rec2.Code, rec2.Body.String(), stub.lastReplaceInput)
		}
	})

	t.Run("comment mention self-mention rejected at HTTP layer", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/records/r1/comments",
			strings.NewReader(`{"body":"hi","mentionMemberIds":["member-a"]}`))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_record_comment_mentions") {
			t.Fatalf("expected 400 invalid_record_comment_mentions, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("record link CRUD, replace, candidates, related view read/query, and attach", func(t *testing.T) {
		const srcID = "01961409-0ed9-720a-902a-100000000001"
		const dstID = "01961409-0ed9-720a-902a-100000000002"
		const rev = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
		stub.linkPage = workitembiz.RecordLinkPage{ConfigRevision: 3, Items: []workitembiz.RecordLinkItem{}}
		stub.candidatePage = workitembiz.RecordLinkCandidatePage{ConfigRevision: 3, SourceID: "src1", FormID: "f1", AnchorRevision: rev, Items: []workitemdata.RecordLinkCandidate{{ID: dstID, Title: "Peer"}}}
		stub.createOptions = workitembiz.RecordLinkViewCreateOptions{TypeID: "bug", ExpectedConfigRevision: 3}
		stub.attachPreview = workitembiz.RelatedViewAttachPreview{PreviewHash: strings.Repeat("a", 64)}
		stub.relatedPage = workitembiz.RecordRelatedViewPage{Name: "Related", FormID: "f1", AnchorRevision: rev, ConfigRevision: 3}

		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/links", strings.NewReader(`{"relationId":"rel","sourceId":"`+srcID+`","targetId":"`+dstID+`"}`))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated || stub.lastLink.TargetID != dstID {
			t.Fatalf("create link got %d %s", rec.Code, rec.Body.String())
		}

		req = httptest.NewRequest(http.MethodDelete, "/api/v1/projects/p1/links/rel/"+srcID+"/"+dstID, nil)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent || stub.lastLink.SourceID != srcID {
			t.Fatalf("delete link got %d %s", rec.Code, rec.Body.String())
		}

		req = httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/links/rel:replace",
			strings.NewReader(`{"direction":"outbound","anchorId":"`+srcID+`","previousId":"old","replacementId":"`+dstID+`","expectedConfigRevision":2}`))
		req.Header.Set("Idempotency-Key", "idem-rep")
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || stub.lastReplaceRel != "rel" || stub.lastIdempotency != "idem-rep" {
			t.Fatalf("replace link got %d %s", rec.Code, rec.Body.String())
		}

		req = httptest.NewRequest(http.MethodGet, "/api/v1/projects/p1/records/"+srcID+"/links?viewId=v1&sourceId=s1", nil)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || stub.lastLinkQuery.ViewID != "v1" || stub.lastLinkQuery.SourceID != "s1" {
			t.Fatalf("list links got %d %s", rec.Code, rec.Body.String())
		}

		req = httptest.NewRequest(http.MethodGet, "/api/v1/projects/p1/records/"+srcID+"/link-candidates?viewId=v1&sourceId=src1&search=bug&adjustable=true", nil)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !stub.lastCandQuery.Adjustable || stub.lastCandQuery.Search != "bug" {
			t.Fatalf("candidates got %d %s", rec.Code, rec.Body.String())
		}

		req = httptest.NewRequest(http.MethodGet, "/api/v1/projects/p1/records/"+srcID+"/related-views/v1/sources/s1/create-options", nil)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || stub.lastViewID != "v1" || stub.lastSourceID != "s1" {
			t.Fatalf("create options got %d %s", rec.Code, rec.Body.String())
		}

		attachBody := `{"items":[{"projectId":"p1","recordId":"` + dstID + `"}],"localGuard":{"expectedConfigRevision":2,"expectedFormId":"f1","expectedAnchorRevision":"` + rev + `"}}`
		req = httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/records/"+srcID+"/related-views/v1/sources/s1:preview-attach", strings.NewReader(attachBody))
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || len(stub.lastAttachIDs) != 1 || stub.lastAttachIDs[0] != dstID {
			t.Fatalf("preview attach got %d %s", rec.Code, rec.Body.String())
		}

		confirmBody := strings.TrimSuffix(attachBody, "}") + `,"previewHash":"` + strings.Repeat("a", 64) + `"}`
		req = httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/records/"+srcID+"/related-views/v1/sources/s1:attach", strings.NewReader(confirmBody))
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || stub.lastPreviewHash != strings.Repeat("a", 64) {
			t.Fatalf("confirm attach got %d %s", rec.Code, rec.Body.String())
		}

		req = httptest.NewRequest(http.MethodGet, "/api/v1/projects/p1/records/"+srcID+"/related-views/v1", nil)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"Related"`) {
			t.Fatalf("read related view got %d %s", rec.Code, rec.Body.String())
		}

		req = httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/records/"+srcID+"/related-views/v1:query", strings.NewReader(`{"limit":5,"sortColumnId":"title","sortDirection":"asc"}`))
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || stub.lastRelatedQuery.Limit != 5 || stub.lastRelatedQuery.SortDirection != "asc" {
			t.Fatalf("query related view got %d %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("cross-space attach delegates via CrossSpaceAttach hook", func(t *testing.T) {
		const srcID = "01961409-0ed9-720a-902a-100000000001"
		const dstID = "01961409-0ed9-720a-902a-100000000002"
		cs := &stubCrossSpaceAttach{
			preview: crossspacemodel.RelatedViewAttachPreview{PreviewHash: strings.Repeat("b", 64)},
			links:   []crossspacemodel.CrossSpaceRecordLink{{ID: "cl-1", RelationID: "rel"}},
		}
		hooks := testHooks()
		hooks.CrossSpaceAttach = cs
		csSrv := kratoshttp.NewServer()
		h := NewHandler(stub, hooks)
		csSrv.Route("/").Handle(http.MethodPost, "/api/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/sources/{viewSourceId}:attach", func(ctx kratoshttp.Context) error {
			return h.AttachRecordRelatedViewItems(ctx, actor)
		})
		body := `{"items":[{"projectId":"peer","recordId":"` + dstID + `"}],"crossSpaceGuard":{"snapshot":"` + strings.Repeat("A", 43) + `","expectedConfigRevision":2,"expectedCrossSpaceFieldBindingsRevision":3,"expectedRelationRevision":4}}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/records/"+srcID+"/related-views/v1/sources/s1:attach", strings.NewReader(body))
		rec := httptest.NewRecorder()
		csSrv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || cs.called != "attach" || !strings.Contains(rec.Body.String(), `"linkId":"cl-1"`) {
			t.Fatalf("cross-space attach got %d %s called=%q", rec.Code, rec.Body.String(), cs.called)
		}
	})

	t.Run("read endpoints validate and serialize responses", func(t *testing.T) {
		const recID = "01961409-0ed9-720a-902a-100000000010"
		const rev = workitembiz.WorkItemRevision("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
		readStub := &stubService{
			workspace:    workitembiz.Workspace{Role: "editor", ConfigRevision: 3},
			record:       workitembiz.Record{ID: recID, Title: "Spec", WorkItemRevision: rev},
			schema:       workitembiz.ProjectRecordSchema{ConfigRevision: 5, Types: []workitemdata.RecordSchemaType{}},
			form:         workitembiz.RecordForm{TypeID: "task", Context: "create", ConfigRevision: 5},
			rollups:      workitembiz.RecordRollups{RecordID: recID, ConfigRevision: 5, Items: []workitemdata.RecordRollupItem{}},
			archivedPage: workitembiz.ArchivedRecordPage{Items: []workitembiz.Record{{ID: recID, Title: "Old", WorkItemRevision: rev}}, NextCursor: "next"},
		}
		readSrv := kratoshttp.NewServer()
		h := NewHandler(readStub, testHooks())
		r := readSrv.Route("/")
		r.Handle(http.MethodGet, "/open/v1/my-work", func(ctx kratoshttp.Context) error { return h.MyWork(ctx, actor) })
		r.Handle(http.MethodGet, "/open/v1/projects/{projectId}/workspace", func(ctx kratoshttp.Context) error { return h.Workspace(ctx, actor) })
		r.Handle(http.MethodGet, "/open/v1/projects/{projectId}/records/archived", func(ctx kratoshttp.Context) error { return h.ArchivedRecords(ctx, actor) })
		r.Handle(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}", func(ctx kratoshttp.Context) error { return h.Record(ctx, actor) })
		r.Handle(http.MethodGet, "/open/v1/projects/{projectId}/record-schema", func(ctx kratoshttp.Context) error { return h.ProjectRecordSchema(ctx, actor) })
		r.Handle(http.MethodGet, "/open/v1/projects/{projectId}/record-types/{typeId}/create-form", func(ctx kratoshttp.Context) error { return h.CreateRecordForm(ctx, actor) })
		r.Handle(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/detail-form", func(ctx kratoshttp.Context) error { return h.RecordDetailForm(ctx, actor) })
		r.Handle(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/rollups", func(ctx kratoshttp.Context) error { return h.RecordRollups(ctx, actor) })
		r.Handle(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/history", func(ctx kratoshttp.Context) error { return h.RecordHistory(ctx, actor) })

		rec := httptest.NewRecorder()
		readSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/open/v1/my-work?limit=15&cursor=c1", nil))
		if rec.Code != http.StatusOK || readStub.lastMyWorkQuery.Limit != 15 || readStub.lastMyWorkQuery.Cursor != "c1" || !strings.Contains(rec.Body.String(), `"items":[]`) {
			t.Fatalf("my-work got %d %s", rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		readSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/open/v1/my-work?limit=0", nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("my-work bad limit got %d", rec.Code)
		}
		rec = httptest.NewRecorder()
		readSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/open/v1/projects/p1/workspace", nil))
		if rec.Code != http.StatusOK || readStub.lastProjectID != "p1" || !strings.Contains(rec.Body.String(), `"role":"editor"`) {
			t.Fatalf("workspace got %d %s", rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		readSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/open/v1/projects/p1/records/"+recID, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"revision":"`+string(rev)+`"`) {
			t.Fatalf("record got %d %s", rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		readSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/open/v1/projects/p1/record-schema", nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"configRevision":5`) {
			t.Fatalf("schema got %d %s", rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		readSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/open/v1/projects/p1/record-types/task/create-form", nil))
		if rec.Code != http.StatusOK || readStub.lastTypeID != "task" {
			t.Fatalf("create-form got %d %s", rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		readSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/open/v1/projects/p1/records/"+recID+"/detail-form", nil))
		if rec.Code != http.StatusOK || readStub.lastRecordID != recID {
			t.Fatalf("detail-form got %d %s", rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		readSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/open/v1/projects/p1/records/"+recID+"/rollups", nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"recordId":"`+recID+`"`) {
			t.Fatalf("rollups got %d %s", rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		readSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/open/v1/projects/p1/records/archived", nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"revision":"`+string(rev)+`"`) || !strings.Contains(rec.Body.String(), `"nextCursor":"next"`) {
			t.Fatalf("archived got %d %s", rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		readSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/open/v1/projects/p1/records/"+recID+"/history", nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"items":[]`) {
			t.Fatalf("history got %d %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("write lifecycle batch node and workflow migration routes", func(t *testing.T) {
		recID := "019b76da-a803-7a87-858d-000000000012"
		rev := workitembiz.WorkItemRevision(strings.Repeat("b", 64))
		nodeRev := workitemdata.RecordNodeRevision(strings.Repeat("c", 64))
		hash := strings.Repeat("d", 64)
		wStub := &stubService{
			record: workitembiz.Record{ID: recID, Title: "Item", WorkItemRevision: rev},
			copyResult: workitembiz.CopyWorkItemResult{DroppedFieldIDs: []string{},
				WorkItemSnapshot: workitembiz.WorkItemSnapshot{Record: workitembiz.Record{ID: recID, Title: "Copied Item"}, Revision: rev}},
		}
		wSrv := kratoshttp.NewServer()
		h := NewHandler(wStub, testHooks())
		r := wSrv.Route("/")
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records", func(ctx kratoshttp.Context) error { return h.CreateWorkItem(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:copy", func(ctx kratoshttp.Context) error { return h.CopyWorkItem(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:preview-type-change", func(ctx kratoshttp.Context) error { return h.PreviewRecordTypeChange(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:change-type", func(ctx kratoshttp.Context) error { return h.ChangeRecordType(ctx, actor) })
		r.Handle(http.MethodPatch, "/open/v1/projects/{projectId}/records/{recordId}", func(ctx kratoshttp.Context) error { return h.UpdateWorkItem(ctx, actor) })
		r.Handle(http.MethodDelete, "/open/v1/projects/{projectId}/records/{recordId}", func(ctx kratoshttp.Context) error { return h.DeleteRecord(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:archive", func(ctx kratoshttp.Context) error { return h.ArchiveRecord(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:restore", func(ctx kratoshttp.Context) error { return h.RestoreArchivedRecord(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:terminate", func(ctx kratoshttp.Context) error { return h.TerminateRecord(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:resume", func(ctx kratoshttp.Context) error { return h.ResumeRecord(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:freeze", func(ctx kratoshttp.Context) error { return h.FreezeRecord(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:unfreeze", func(ctx kratoshttp.Context) error { return h.UnfreezeRecord(ctx, actor) })
		r.Handle(http.MethodGet, "/open/v1/projects/{projectId}/record-recycle-bin", func(ctx kratoshttp.Context) error { return h.RecordRecycleBin(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/record-recycle-bin/{recordId}:restore", func(ctx kratoshttp.Context) error { return h.RestoreRecordFromRecycleBin(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-update:preview", func(ctx kratoshttp.Context) error { return h.PreviewRecordBatchUpdate(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-update:apply", func(ctx kratoshttp.Context) error { return h.ApplyRecordBatchUpdate(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-transition:preview", func(ctx kratoshttp.Context) error { return h.PreviewRecordBatchTransition(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-transition:apply", func(ctx kratoshttp.Context) error { return h.ApplyRecordBatchTransition(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-transition:targets", func(ctx kratoshttp.Context) error { return h.RecordTransitionTargets(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records:capabilities", func(ctx kratoshttp.Context) error { return h.RecordCapabilities(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records:attachments", func(ctx kratoshttp.Context) error { return h.RecordAttachments(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records:rank", func(ctx kratoshttp.Context) error { return h.RankRecords(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-lifecycle:preview", func(ctx kratoshttp.Context) error { return h.PreviewRecordBatchLifecycle(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-lifecycle:apply", func(ctx kratoshttp.Context) error { return h.ApplyRecordBatchLifecycle(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-node-action:preview", func(ctx kratoshttp.Context) error { return h.PreviewRecordBatchNodeAction(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-node-action:apply", func(ctx kratoshttp.Context) error { return h.ApplyRecordBatchNodeAction(ctx, actor) })
		r.Handle(http.MethodGet, "/open/v1/projects/{projectId}/records/{recordId}/node-flow", func(ctx kratoshttp.Context) error { return h.RecordNodeFlow(ctx, actor) })
		r.Handle(http.MethodPut, "/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}/assignees", func(ctx kratoshttp.Context) error { return h.SetRecordNodeAssignees(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}:act", func(ctx kratoshttp.Context) error { return h.ActOnRecordNode(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}:actFromNotification", func(ctx kratoshttp.Context) error { return h.ActOnRecordNodeFromNotification(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/record-node-intents/{intentId}:withdraw", func(ctx kratoshttp.Context) error { return h.WithdrawRecordNodeIntent(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/workflow-migrations:preview", func(ctx kratoshttp.Context) error { return h.PreviewRecordWorkflowMigration(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/workflow-migrations:apply", func(ctx kratoshttp.Context) error { return h.ApplyRecordWorkflowMigration(ctx, actor) })

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records", strings.NewReader(`{"typeId":"task","title":"Hello"}`))
		req.Header.Set("Idempotency-Key", "k1")
		wSrv.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated || wStub.lastIdempotency != "k1" || !strings.Contains(rec.Body.String(), `"revision":"`+string(rev)+`"`) {
			t.Fatalf("create got %d %s", rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		wSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, "/open/v1/projects/p1/records/"+recID, strings.NewReader(`{"revision":"`+string(rev)+`"}`)))
		if rec.Code != http.StatusOK {
			t.Fatalf("update got %d %s", rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		wSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":archive", strings.NewReader(`{"revision":"`+string(rev)+`"}`)))
		if rec.Code != http.StatusOK {
			t.Fatalf("archive got %d %s", rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		wSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/open/v1/projects/p1/records/"+recID+"?revision="+string(rev), nil))
		if rec.Code != http.StatusNoContent {
			t.Fatalf("delete got %d %s", rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		wSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/open/v1/projects/p1/record-recycle-bin", nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"items":[]`) {
			t.Fatalf("recycle bin got %d %s", rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		wSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/record-recycle-bin/"+recID+":restore", strings.NewReader(`{"revision":"`+string(rev)+`"}`)))
		if rec.Code != http.StatusOK {
			t.Fatalf("restore recycle got %d %s", rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/batch-lifecycle:apply", strings.NewReader(`{"action":"archive","expectedConfigRevision":1,"previewHash":"`+hash+`","items":[{"id":"`+recID+`","revision":"`+string(rev)+`"}]}`))
		req.Header.Set("Idempotency-Key", "k2")
		wSrv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || wStub.lastIdempotency != "k2" {
			t.Fatalf("batch lifecycle apply got %d %s", rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+"/node-flow/nodes/n1:act", strings.NewReader(`{"revision":"`+string(nodeRev)+`","attempt":1,"action":"confirm"}`))
		req.Header.Set("Idempotency-Key", "k3")
		wSrv.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted || wStub.lastIdempotency != "k3" {
			t.Fatalf("act node got %d %s", rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		wSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/record-node-intents/"+recID+":withdraw", nil))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("withdraw got %d %s", rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		wSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/workflow-migrations:apply", strings.NewReader(`{"expectedConfigRevision":1,"records":[{"recordId":"`+recID+`","expectedRevision":"`+string(rev)+`"}],"previewHash":"`+hash+`"}`)))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"revision":"`+string(rev)+`"`) {
			t.Fatalf("workflow migration apply got %d %s", rec.Code, rec.Body.String())
		}

		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":copy", strings.NewReader(`{}`))
		wSrv.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated || wStub.lastProjectID != "p1" || wStub.lastRecordID != recID ||
			wStub.lastCopyInput.Title != nil || wStub.lastCopyInput.IncludeSubtasks ||
			!strings.HasPrefix(rec.Body.String(), `{"item":{"id":"`+recID) || !strings.Contains(rec.Body.String(), `"revision":"`+string(rev)+`"`) ||
			!strings.Contains(rec.Body.String(), `"droppedFieldIds":[]`) {
			t.Fatalf("copy default got %d %s input=%+v", rec.Code, rec.Body.String(), wStub.lastCopyInput)
		}

		wStub.copyResult.DroppedFieldIDs = []string{"priority", "files"}
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":copy",
			strings.NewReader(`{"title":"Custom copy","includeSubtasks":true}`))
		req.Header.Set("Idempotency-Key", "copy-k1")
		wSrv.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated || wStub.lastIdempotency != "copy-k1" ||
			wStub.lastCopyInput.Title == nil || *wStub.lastCopyInput.Title != "Custom copy" || !wStub.lastCopyInput.IncludeSubtasks ||
			!strings.Contains(rec.Body.String(), `"droppedFieldIds":["priority","files"]`) {
			t.Fatalf("copy with options got %d %s input=%+v", rec.Code, rec.Body.String(), wStub.lastCopyInput)
		}

		wStub.typeChangePreview = workitembiz.RecordTypeChangePreview{
			PreviewHash: hash, Action: "change", TargetWorkflowID: "wf-2", TargetStatusID: "open",
			AvailableWorkflows: []workitemmodel.RecordWorkflowMigrationOption{},
			Fields:             []workitemmodel.RecordTypeChangeFieldMappingPreview{},
			MissingFieldIDs:    []string{},
			DroppedLinks:       []workitemmodel.RecordTypeChangeDroppedLink{},
			Issues:             []configmodel.ConfigurationIssue{},
		}
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":preview-type-change",
			strings.NewReader(`{"targetTypeId":"requirement","expectedRevision":"`+string(rev)+`","fieldMappings":[{"sourceFieldId":"f1","targetFieldId":"f2"}],"values":{"f3":"hello"}}`))
		wSrv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || wStub.lastProjectID != "p1" || wStub.lastRecordID != recID ||
			wStub.lastTypeChangeInput.TargetTypeID != "requirement" || len(wStub.lastTypeChangeInput.FieldMappings) != 1 ||
			!strings.Contains(rec.Body.String(), `"action":"change"`) {
			t.Fatalf("preview type change got %d %s input=%+v", rec.Code, rec.Body.String(), wStub.lastTypeChangeInput)
		}

		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":change-type",
			strings.NewReader(`{"targetTypeId":"requirement","expectedRevision":"`+string(rev)+`","previewHash":"`+hash+`"}`))
		wSrv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || wStub.lastPreviewHash != hash || !strings.Contains(rec.Body.String(), `"revision":"`+string(rev)+`"`) {
			t.Fatalf("change type got %d %s hash=%q", rec.Code, rec.Body.String(), wStub.lastPreviewHash)
		}

		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":change-type",
			strings.NewReader(`{"targetTypeId":"requirement","expectedRevision":"`+string(rev)+`"}`))
		wSrv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"invalid_workflow_migration_preview"`) {
			t.Fatalf("change type without previewHash got %d %s", rec.Code, rec.Body.String())
		}

		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":terminate",
			strings.NewReader(`{"revision":"`+string(rev)+`","reasonId":"dup","note":"not needed"}`))
		wSrv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || wStub.lastTerminateInput.Revision != rev ||
			wStub.lastTerminateInput.ReasonID != "dup" || wStub.lastTerminateInput.Note != "not needed" ||
			!strings.Contains(rec.Body.String(), `"revision":"`+string(rev)+`"`) {
			t.Fatalf("terminate got %d %s input=%+v", rec.Code, rec.Body.String(), wStub.lastTerminateInput)
		}

		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":resume",
			strings.NewReader(`{"revision":"`+string(rev)+`","note":"back"}`))
		wSrv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || wStub.lastResumeInput.Revision != rev || wStub.lastResumeInput.Note != "back" {
			t.Fatalf("resume got %d %s input=%+v", rec.Code, rec.Body.String(), wStub.lastResumeInput)
		}

		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":freeze",
			strings.NewReader(`{"revision":"`+string(rev)+`","note":"hold"}`))
		wSrv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || wStub.lastFreezeInput.Revision != rev || wStub.lastFreezeInput.Note != "hold" {
			t.Fatalf("freeze got %d %s input=%+v", rec.Code, rec.Body.String(), wStub.lastFreezeInput)
		}

		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":unfreeze",
			strings.NewReader(`{"revision":"`+string(rev)+`","note":"go"}`))
		wSrv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || wStub.lastUnfreezeInput.Revision != rev || wStub.lastUnfreezeInput.Note != "go" {
			t.Fatalf("unfreeze got %d %s input=%+v", rec.Code, rec.Body.String(), wStub.lastUnfreezeInput)
		}

		for _, action := range []string{":terminate", ":resume", ":freeze", ":unfreeze"} {
			rec = httptest.NewRecorder()
			wSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+action, strings.NewReader(`{}`)))
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"invalid_revision"`) {
				t.Fatalf("%s without revision got %d %s", action, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("terminate and freeze reject unknown JSON properties", func(t *testing.T) {
		hooks := testHooks()
		hooks.ValidateObjectProperties = func(raw []byte, allowed ...string) error {
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(raw, &obj); err != nil {
				return err
			}
			for key := range obj {
				found := false
				for _, allow := range allowed {
					if key == allow {
						found = true
						break
					}
				}
				if !found {
					return errors.New("unknown property: " + key)
				}
			}
			return nil
		}
		strictSrv := kratoshttp.NewServer()
		h := NewHandler(&stubService{}, hooks)
		r := strictSrv.Route("/")
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:terminate", func(ctx kratoshttp.Context) error { return h.TerminateRecord(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:resume", func(ctx kratoshttp.Context) error { return h.ResumeRecord(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:freeze", func(ctx kratoshttp.Context) error { return h.FreezeRecord(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:unfreeze", func(ctx kratoshttp.Context) error { return h.UnfreezeRecord(ctx, actor) })
		rev := strings.Repeat("b", 64)
		for _, tc := range []struct {
			action string
			body   string
		}{
			{":terminate", `{"revision":"` + rev + `","extra":1}`},
			{":resume", `{"revision":"` + rev + `","reasonId":"dup"}`},
			{":freeze", `{"revision":"` + rev + `","reasonId":"dup"}`},
			{":unfreeze", `{"revision":"` + rev + `","extra":true}`},
		} {
			rec := httptest.NewRecorder()
			strictSrv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/r1"+tc.action, strings.NewReader(tc.body)))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s accepted unknown property: %d %s", tc.action, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("copy rejects unknown JSON properties via ValidateObjectProperties", func(t *testing.T) {
		hooks := testHooks()
		var checkedKeys []string
		hooks.ValidateObjectProperties = func(raw []byte, allowed ...string) error {
			checkedKeys = append([]string(nil), allowed...)
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(raw, &obj); err != nil {
				return err
			}
			for key := range obj {
				found := false
				for _, allow := range allowed {
					if key == allow {
						found = true
						break
					}
				}
				if !found {
					return errors.New("unknown property: " + key)
				}
			}
			return nil
		}
		strictSrv := kratoshttp.NewServer()
		h := NewHandler(&stubService{}, hooks)
		strictSrv.Route("/").Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:copy", func(ctx kratoshttp.Context) error {
			return h.CopyWorkItem(ctx, actor)
		})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/r1:copy",
			strings.NewReader(`{"title":"x","targetProjectId":"other"}`))
		strictSrv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || len(checkedKeys) != 2 || checkedKeys[0] != "title" || checkedKeys[1] != "includeSubtasks" {
			t.Fatalf("expected 400 rejecting unknown property, got %d body=%s allowed=%v", rec.Code, rec.Body.String(), checkedKeys)
		}
	})

	_ = workitemmodel.MaxRecordCommentBodyBytes
}

func TestUpdateRecordFieldGroupAndQueryRecordHistoryHandlers(t *testing.T) {
	subject, err := authz.NewMemberSubject("demo", "zhou")
	if err != nil {
		t.Fatal(err)
	}
	actor := workitembiz.Actor{Subject: subject, RequestID: "req-fg-hist"}
	const recID = "01961409-0ed9-720a-902a-100000000001"
	rev := workitembiz.WorkItemRevision(strings.Repeat("c", 64))

	stub := &stubService{
		record: workitembiz.Record{ID: recID, WorkItemRevision: rev},
		historyQueryPage: workitembiz.RecordHistoryQueryPage{
			Items: []workitembiz.RecordHistoryQueryEntry{{
				RecordHistoryEntry: workitembiz.RecordHistoryEntry{ID: "ev-1", Type: "work_item.created", Data: json.RawMessage(`{}`)},
				RecordID:           recID,
			}},
		},
	}
	hooks := testHooks()
	hooks.ValidateObjectMembers = func(raw []byte, _ bool, visit func(string, json.RawMessage) error, _ ...string) error {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return err
		}
		for k, v := range obj {
			if string(v) == "null" {
				return errors.New("null field: " + k)
			}
			if visit != nil {
				if err := visit(k, v); err != nil {
					return err
				}
			}
		}
		return nil
	}
	h := NewHandler(stub, hooks)
	srv := kratoshttp.NewServer()
	r := srv.Route("/")
	r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:update-field-group", func(ctx kratoshttp.Context) error {
		return h.UpdateRecordFieldGroup(ctx, actor)
	})
	r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records:query-history", func(ctx kratoshttp.Context) error {
		return h.QueryRecordHistory(ctx, actor)
	})

	// Valid append, replace (with null in expected), remove.
	for _, body := range []string{
		`{"fieldId":"bids","action":"append","group":{"vendor":"A"}}`,
		`{"fieldId":"bids","action":"replace","index":0,"expected":{"vendor":"A","note":null},"group":{"vendor":"B"}}`,
		`{"fieldId":"bids","action":"remove","index":0,"expected":{"vendor":"B"}}`,
	} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":update-field-group", strings.NewReader(body)))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"revision":"`+string(rev)+`"`) {
			t.Fatalf("valid update-field-group %s got %d %s", body, rec.Code, rec.Body.String())
		}
	}
	// Invalid update-field-group payloads.
	for _, body := range []string{
		`{"fieldId":"bids","action":"append","index":0,"group":{"vendor":"A"}}`,
		`{"fieldId":"bids","action":"append","expected":{"vendor":"A"},"group":{"vendor":"A"}}`,
		`{"fieldId":"bids","action":"replace","expected":{"vendor":"A"},"group":{"vendor":"B"}}`,
		`{"fieldId":"bids","action":"replace","index":-1,"expected":{"vendor":"A"},"group":{"vendor":"B"}}`,
		`{"fieldId":"bids","action":"remove","index":0,"expected":{"vendor":"A"},"group":{"vendor":"B"}}`,
		`{"fieldId":"bids","action":"other","group":{"vendor":"A"}}`,
		`{"fieldId":"bids","action":"append","group":{"vendor":"A"},"extra":1}`,
	} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":update-field-group", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid update-field-group %s got %d %s", body, rec.Code, rec.Body.String())
		}
	}

	// Valid query-history.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records:query-history",
		strings.NewReader(`{"recordIds":["`+recID+`"],"memberIds":["zhou"],"eventTypes":["work_item.created"],"from":"2026-01-01T00:00:00Z","to":"2026-06-01T00:00:00Z","limit":20}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"recordId":"`+recID+`"`) || stub.lastHistoryQueryInput.Limit != 20 {
		t.Fatalf("valid query-history got %d %s input=%+v", rec.Code, rec.Body.String(), stub.lastHistoryQueryInput)
	}
	// Invalid query-history payloads.
	for _, body := range []string{
		`{"recordIds":[]}`,
		`{"recordIds":["not-a-uuid"]}`,
		`{"recordIds":["` + recID + `","` + recID + `"]}`,
		`{"memberIds":[]}`,
		`{"eventTypes":[]}`,
		`{"from":"2026-01-01"}`,
		`{"from":"2026-06-01T00:00:00Z","to":"2026-01-01T00:00:00Z"}`,
		`{"from":"2025-01-01T00:00:00Z","to":"2026-06-01T00:00:00Z"}`,
		`{"limit":0}`,
		`{"limit":101}`,
		`{"unknown":1}`,
	} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records:query-history", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid query-history %s got %d %s", body, rec.Code, rec.Body.String())
		}
	}
}

func TestRecordMoveHandlers(t *testing.T) {
	subject, err := authz.NewMemberSubject("demo", "zhou")
	if err != nil {
		t.Fatal(err)
	}
	actor := workitembiz.Actor{Subject: subject, RequestID: "req-move"}
	const recID = "01961409-0ed9-720a-902a-100000000001"
	const targetID = "01961409-0ed9-720a-902a-100000000002"
	rev := workitembiz.WorkItemRevision(strings.Repeat("a", 64))
	hash := strings.Repeat("b", 64)

	stub := &stubService{
		movePreview: workitembiz.RecordMovePreview{
			PreviewHash:      hash,
			CanMove:          true,
			TargetType:       &workitembiz.RecordMoveTargetType{ID: "req", Key: "req", Name: "需求"},
			MappedFields:     []workitembiz.RecordTypeChangeFieldMappingPreview{},
			DroppedFieldIDs:  []string{},
			DroppedOptions:   []workitembiz.RecordMoveDroppedOption{},
			MissingFieldIDs:  []string{},
			DroppedMemberIDs: []string{},
			Blockers:         []configmodel.ConfigurationIssue{},
		},
		record: workitembiz.Record{
			ID:               targetID,
			Title:            "Moved item",
			WorkItemRevision: rev,
			MovedFrom: &workitembiz.RecordMoveReference{
				ProjectID: "p1", RecordID: recID, DisplayCode: "SRC-1", Title: "Moved item",
			},
		},
	}
	hooks := testHooks()
	hooks.ValidateObjectMembers = func(raw []byte, _ bool, visit func(string, json.RawMessage) error, _ ...string) error {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return err
		}
		for k, v := range obj {
			if visit != nil {
				if err := visit(k, v); err != nil {
					return err
				}
			}
		}
		return nil
	}
	h := NewHandler(stub, hooks)
	srv := kratoshttp.NewServer()
	r := srv.Route("/")
	r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:preview-move", func(ctx kratoshttp.Context) error {
		return h.PreviewRecordMove(ctx, actor)
	})
	r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:move", func(ctx kratoshttp.Context) error {
		return h.MoveRecord(ctx, actor)
	})

	// Valid preview request.
	previewBody := `{"targetProjectId":"p2","typeId":"req","fieldMapping":[{"sourceFieldId":"f1","targetFieldId":"f2"}],"optionMapping":[{"sourceFieldId":"f1","sourceOptionId":"o1","targetOptionId":"o2"}],"includeComments":false}`
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":preview-move", strings.NewReader(previewBody)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"previewHash":"`+hash+`"`) ||
		stub.lastProjectID != "p1" || stub.lastRecordID != recID || stub.lastMoveInput.TargetProjectID != "p2" ||
		stub.lastMoveInput.IncludeComments == nil || *stub.lastMoveInput.IncludeComments {
		t.Fatalf("preview-move got %d %s input=%+v", rec.Code, rec.Body.String(), stub.lastMoveInput)
	}

	// Valid move request returns 201 with Idempotency-Key forwarded.
	moveBody := `{"targetProjectId":"p2","previewHash":"` + hash + `","revision":"` + string(rev) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":move", strings.NewReader(moveBody))
	req.Header.Set("Idempotency-Key", "move-key-1")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"movedFrom"`) ||
		stub.lastIdempotency != "move-key-1" || stub.lastMoveRevision != rev || stub.lastPreviewHash != hash {
		t.Fatalf("move got %d %s rev=%q hash=%q key=%q", rec.Code, rec.Body.String(), stub.lastMoveRevision, stub.lastPreviewHash, stub.lastIdempotency)
	}

	// Invalid preview payloads (extra fields, revision/previewHash not allowed on preview, bad IDs).
	for _, body := range []string{
		`{}`,
		`{"targetProjectId":"p2","previewHash":"` + hash + `"}`,
		`{"targetProjectId":"p2","unknown":1}`,
		`{"targetProjectId":"p2","fieldMapping":[{"sourceFieldId":"f1","targetFieldId":"f2","extra":1}]}`,
		`{"targetProjectId":"p2","optionMapping":[{"sourceFieldId":"f1","sourceOptionId":"o1","targetOptionId":"bad id"}]}`,
	} {
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":preview-move", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid preview-move %s got %d %s", body, rec.Code, rec.Body.String())
		}
	}

	// Invalid move payloads (missing revision or previewHash).
	for _, body := range []string{
		`{"targetProjectId":"p2","previewHash":"` + hash + `"}`,
		`{"targetProjectId":"p2","revision":"` + string(rev) + `"}`,
		`{"targetProjectId":"p2","previewHash":"` + hash + `","revision":"not-a-rev"}`,
	} {
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":move", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid move %s got %d %s", body, rec.Code, rec.Body.String())
		}
	}
}

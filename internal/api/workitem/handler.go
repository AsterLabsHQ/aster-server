// Package workitem serves the work-item lifecycle, batch, node-flow, workflow
// migration, read, collaboration, attachment, role default bindings, links,
// and local related view HTTP routes.
package workitem

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/contracts/crossspacecontract"
	domain "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/platform/files"
)

// Service is the workitem domain surface used by the HTTP adapter.
type Service interface {
	RecordComments(context.Context, domain.Actor, string, string, domain.RecordPageQuery) (domain.RecordCommentPage, error)
	RecordComment(context.Context, domain.Actor, string, string, string) (domain.RecordComment, error)
	CreateRecordComment(context.Context, domain.Actor, string, string, domain.CreateRecordCommentInput, string) (domain.RecordComment, error)
	UpdateRecordComment(context.Context, domain.Actor, string, string, string, domain.UpdateRecordCommentInput) (domain.RecordComment, error)
	DeleteRecordComment(context.Context, domain.Actor, string, string, string, int64) error
	RecordFollowers(context.Context, domain.Actor, string, string, domain.RecordPageQuery) (domain.RecordFollowerPage, error)
	SetRecordFollower(context.Context, domain.Actor, string, string, string, bool) error
	FollowedRecords(context.Context, domain.Actor, domain.FollowedRecordQuery) (domain.FollowedRecordPage, error)
	CreateFileUpload(context.Context, domain.Actor, string, files.CreateInput, string) (files.Upload, error)
	GetFileUpload(context.Context, domain.Actor, string, string) (files.Upload, error)
	CancelFileUpload(context.Context, domain.Actor, string, string) error
	SignFileUploadParts(context.Context, domain.Actor, string, string, []files.PartInput) ([]files.SignedPart, error)
	CompleteFileUpload(context.Context, domain.Actor, string, string, []files.CompletedPart) (files.Upload, error)
	DownloadWorkItemAttachment(context.Context, domain.Actor, string, string, string) (domain.WorkItemAttachmentDownload, error)
	ProjectRoleDefaultBindings(context.Context, domain.Actor, string) (domain.ProjectRoleDefaultBindings, error)
	ReplaceProjectRoleDefaultBindings(context.Context, domain.Actor, string, domain.ReplaceProjectRoleDefaultBindingsInput) (domain.ProjectRoleDefaultBindings, error)
	ListRecordLinks(context.Context, domain.Actor, string, string, domain.RecordLinkQueryInput) (domain.RecordLinkPage, error)
	CreateLink(context.Context, domain.Actor, string, domain.CreateLinkInput) (domain.Link, error)
	DeleteLink(context.Context, domain.Actor, string, domain.Link) error
	ReplaceLink(context.Context, domain.Actor, string, string, domain.ReplaceLinkInput, string) (domain.Link, error)
	ListRecordLinkCandidates(context.Context, domain.Actor, string, string, domain.RecordLinkCandidateQuery) (domain.RecordLinkCandidatePage, error)
	LocalRelatedViewCreateOptions(context.Context, domain.Actor, string, string, string, string) (domain.RecordLinkViewCreateOptions, error)
	PreviewLocalRelatedViewAttach(context.Context, domain.Actor, string, string, domain.RecordLinkViewAttachGuard, []string) (domain.RelatedViewAttachPreview, error)
	ConfirmLocalRelatedViewAttach(context.Context, domain.Actor, string, string, domain.RecordLinkViewAttachGuard, []string, string) ([]domain.Link, error)
	CreateRecordLinkFromView(context.Context, domain.Actor, string, string, domain.CreateRecordLinkFromViewInput) (domain.Link, error)
	BatchCreateRecordLinksFromView(context.Context, domain.Actor, string, string, domain.RecordLinkViewAttachGuard, []string) ([]domain.Link, error)
	ReadRecordRelatedView(context.Context, domain.Actor, string, string, string, domain.RecordPageQuery) (domain.RecordRelatedViewPage, error)
	QueryRecordRelatedView(context.Context, domain.Actor, string, string, string, domain.RecordRelatedViewQuery) (domain.RecordRelatedViewPage, error)
	MyWork(context.Context, domain.Actor, domain.MyWorkQuery) (domain.MyWorkPage, error)
	Workspace(context.Context, domain.Actor, string) (domain.Workspace, error)
	Record(context.Context, domain.Actor, string, string) (domain.Record, error)
	ProjectRecordSchema(context.Context, domain.Actor, string) (domain.ProjectRecordSchema, error)
	CreateRecordForm(context.Context, domain.Actor, string, string) (domain.RecordForm, error)
	RecordDetailForm(context.Context, domain.Actor, string, string) (domain.RecordForm, error)
	RecordRollups(context.Context, domain.Actor, string, string) (domain.RecordRollups, error)
	ArchivedRecords(context.Context, domain.Actor, string, domain.RecordPageQuery) (domain.ArchivedRecordPage, error)
	RecordHistory(context.Context, domain.Actor, string, string, domain.RecordPageQuery) (domain.RecordHistoryPage, error)
	CreateWorkItem(context.Context, domain.Actor, string, domain.CreateWorkItemInput, string) (domain.Record, error)
	UpdateWorkItem(context.Context, domain.Actor, string, string, domain.UpdateWorkItemInput) (domain.Record, error)
	SetRecordArchived(context.Context, domain.Actor, string, string, domain.WorkItemRevision, bool) (domain.Record, error)
	DeleteRecord(context.Context, domain.Actor, string, string, domain.WorkItemRevision) error
	RecordRecycleBin(context.Context, domain.Actor, string, domain.RecordPageQuery) (domain.RecordRecycleBinPage, error)
	RestoreRecordFromRecycleBin(context.Context, domain.Actor, string, string, domain.WorkItemRevision) (domain.RecordRecycleBinEntry, error)
	PreviewRecordBatchUpdate(context.Context, domain.Actor, string, domain.RecordBatchUpdateInput) (domain.RecordBatchUpdatePreview, error)
	ApplyRecordBatchUpdate(context.Context, domain.Actor, string, domain.RecordBatchUpdateInput) (domain.WorkItemBatchResult, error)
	PreviewRecordBatchTransition(context.Context, domain.Actor, string, domain.RecordBatchTransitionInput) (domain.RecordBatchUpdatePreview, error)
	ApplyRecordBatchTransition(context.Context, domain.Actor, string, domain.RecordBatchTransitionInput) (domain.WorkItemBatchResult, error)
	PreviewRecordBatchLifecycle(context.Context, domain.Actor, string, domain.RecordBatchLifecycleInput) (domain.RecordBatchLifecyclePreview, error)
	ApplyRecordBatchLifecycle(context.Context, domain.Actor, string, domain.RecordBatchLifecycleInput) (domain.RecordBatchLifecycleResult, error)
	PreviewRecordNodeIntentBatch(context.Context, domain.Actor, string, domain.RecordBatchNodeActionInput) (domain.RecordBatchUpdatePreview, error)
	EnqueueRecordNodeIntentBatch(context.Context, domain.Actor, string, domain.RecordBatchNodeActionInput) (domain.RecordNodeIntentReceipt, error)
	RecordNodeSubmissionFlow(context.Context, domain.Actor, string, string) (domain.RecordNodeFlow, error)
	EnqueueRecordNodeIntent(context.Context, domain.Actor, string, string, string, string, domain.RecordNodeActionInput) (domain.RecordNodeIntentReceipt, error)
	EnqueueRecordNodeNotificationIntent(context.Context, domain.Actor, string, string, string, string, string, domain.RecordNodeActionInput) (domain.RecordNodeIntentReceipt, error)
	WithdrawRecordNodeIntent(context.Context, domain.Actor, string, string) (domain.RecordNodeIntentReceipt, error)
	SetRecordNodeAssignees(context.Context, domain.Actor, string, string, string, domain.SetRecordNodeAssigneesInput) (domain.RecordNodeFlow, error)
	PreviewRecordWorkflowMigration(context.Context, domain.Actor, string, domain.RecordWorkflowMigrationInput) (domain.RecordWorkflowMigrationPreview, error)
	ApplyRecordWorkflowMigration(context.Context, domain.Actor, string, domain.RecordWorkflowMigrationInput, string) (domain.RecordWorkflowMigrationResult, error)
}

// CrossSpaceAttachService dispatches the cross-space branch of detail related-view
// preview-attach and attach endpoints.
type CrossSpaceAttachService interface {
	Preview(ctx kratoshttp.Context, actor domain.Actor, projectID, recordID string, guard crossspacecontract.CrossSpaceRelatedViewGuard, items []crossspacecontract.RelatedViewAttachTarget) (crossspacecontract.RelatedViewAttachPreview, error)
	Attach(ctx kratoshttp.Context, actor domain.Actor, projectID, recordID string, guard crossspacecontract.CrossSpaceRelatedViewGuard, items []crossspacecontract.RelatedViewAttachTarget, previewHash string) ([]crossspacecontract.CrossSpaceRecordLink, error)
}

// Hooks reuse the shared HTTP validation and response policies from the API root.
type Hooks struct {
	JSONBodyLimit                       int64
	ConfigJSONBodyLimit                 int64
	RecordValueJSONBodyLimit            int64
	ReadJSON                            func(kratoshttp.Context, int64, func([]byte) error, any) bool
	ValidateObject                      func([]byte) error
	ValidateObjectMembers               func([]byte, bool, func(string, json.RawMessage) error, ...string) error
	ValidateObjectProperties            func([]byte, ...string) error
	ValidateCreateRecordJSON            func([]byte) error
	ValidateUpdateRecordJSON            func([]byte) error
	ValidateFieldAssignmentsJSON        func([]byte) error
	ValidateConfigurationJSON           func([]byte) error
	ValidateMappedViewOperationProperty func(string, json.RawMessage) error
	ValidateRecordTreeQueryProperty     func(string, json.RawMessage) (bool, error)
	ValidIdentifier                     func(string) bool
	ValidIdentifiers                    func([]string) bool
	ValidRoleAssignments                func(map[string][]string) bool
	ValidRecordPlanPreviewHash          func(string) bool
	LimitRequestBody                    func(kratoshttp.Context, int64) io.ReadCloser
	RequestHasBody                      func(*http.Request) bool
	ReadIdempotencyKey                  func(kratoshttp.Context) (string, bool)
	ReadRecordPage                      func(kratoshttp.Context) (domain.RecordPageQuery, bool)
	ReadRecordPageValues                func(kratoshttp.Context, url.Values, int) (domain.RecordPageQuery, bool)
	ReadRecycleBinPage                  func(kratoshttp.Context) (domain.RecordPageQuery, bool)
	CrossSpaceAttach                    CrossSpaceAttachService
	WriteError                          func(kratoshttp.Context, int, string, string) error
	HandleError                         func(kratoshttp.Context, string, error) error
}

// Handler binds work-item collaboration, link, and related-view HTTP requests
// to a workitem Service.
type Handler struct {
	service Service
	hooks   Hooks
}

// NewHandler constructs a workitem HTTP Handler.
func NewHandler(service Service, hooks Hooks) *Handler {
	return &Handler{service: service, hooks: hooks}
}

func (h *Handler) requireService(ctx kratoshttp.Context, actor domain.Actor) (bool, error) {
	if h.service != nil {
		return true, nil
	}
	return false, h.hooks.HandleError(ctx, actor.RequestID, errors.New("workitem service not configured"))
}

func (h *Handler) validViewSourceQuery(values url.Values) bool {
	if !values.Has("viewId") && !values.Has("sourceId") {
		return true
	}
	return h.hooks.ValidIdentifier(values.Get("viewId")) && h.hooks.ValidIdentifier(values.Get("sourceId"))
}

func readJSON[T any](h *Handler, ctx kratoshttp.Context, sizeLimit int64, validate func([]byte) error) (T, bool) {
	var input T
	if !h.hooks.ReadJSON(ctx, sizeLimit, validate, &input) {
		var zero T
		return zero, false
	}
	return input, true
}

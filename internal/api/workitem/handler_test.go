package workitem

import (
	"bytes"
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

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/crossspacekit"
	domain "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/workitemkit"
)

type stubService struct {
	commentsPage  domain.RecordCommentPage
	comment       domain.RecordComment
	followers     domain.RecordFollowerPage
	followed      domain.FollowedRecordPage
	attachment    domain.WorkItemAttachment
	attachmentB   []byte
	bindings      domain.ProjectRoleDefaultBindings
	linkPage      domain.RecordLinkPage
	link          domain.Link
	candidatePage domain.RecordLinkCandidatePage
	createOptions domain.RecordLinkViewCreateOptions
	attachPreview domain.RelatedViewAttachPreview
	relatedPage   domain.RecordRelatedViewPage
	myWorkPage    domain.MyWorkPage
	workspace     domain.Workspace
	record        domain.Record
	schema        domain.ProjectRecordSchema
	form          domain.RecordForm
	rollups       domain.RecordRollups
	archivedPage  domain.ArchivedRecordPage
	historyPage   domain.RecordHistoryPage
	err           error

	lastProjectID     string
	lastRecordID      string
	lastTypeID        string
	lastMyWorkQuery   domain.MyWorkQuery
	lastPageQuery     domain.RecordPageQuery
	lastCommentID     string
	lastMemberID      string
	lastFollowing     bool
	lastIdempotency   string
	lastDeleteRev     int64
	lastUploadName    string
	lastUploadBytes   []byte
	lastDownloadID    string
	lastReplaceInput  domain.ReplaceProjectRoleDefaultBindingsInput
	lastLinkQuery     domain.RecordLinkQueryInput
	lastLink          domain.Link
	lastReplaceRel    string
	lastReplaceLink   domain.ReplaceLinkInput
	lastCandQuery     domain.RecordLinkCandidateQuery
	lastViewID        string
	lastSourceID      string
	lastAttachGuard   domain.RecordLinkViewAttachGuard
	lastAttachIDs     []string
	lastPreviewHash   string
	lastViewLinkInput domain.CreateRecordLinkFromViewInput
	lastRelatedQuery  domain.RecordRelatedViewQuery
}

func (s *stubService) RecordComments(_ context.Context, _ domain.Actor, projectID, recordID string, _ domain.RecordPageQuery) (domain.RecordCommentPage, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return s.commentsPage, s.err
}

func (s *stubService) RecordComment(_ context.Context, _ domain.Actor, projectID, recordID, commentID string) (domain.RecordComment, error) {
	s.lastProjectID, s.lastRecordID, s.lastCommentID = projectID, recordID, commentID
	return s.comment, s.err
}

func (s *stubService) CreateRecordComment(_ context.Context, _ domain.Actor, projectID, recordID string, input domain.CreateRecordCommentInput, key string) (domain.RecordComment, error) {
	s.lastProjectID, s.lastRecordID, s.lastIdempotency = projectID, recordID, key
	out := s.comment
	if out.Body == "" {
		out.Body = input.Body
	}
	return out, s.err
}

func (s *stubService) UpdateRecordComment(_ context.Context, _ domain.Actor, projectID, recordID, commentID string, input domain.UpdateRecordCommentInput) (domain.RecordComment, error) {
	s.lastProjectID, s.lastRecordID, s.lastCommentID = projectID, recordID, commentID
	out := s.comment
	if out.Body == "" {
		out.Body = input.Body
	}
	return out, s.err
}

func (s *stubService) DeleteRecordComment(_ context.Context, _ domain.Actor, projectID, recordID, commentID string, revision int64) error {
	s.lastProjectID, s.lastRecordID, s.lastCommentID, s.lastDeleteRev = projectID, recordID, commentID, revision
	return s.err
}

func (s *stubService) RecordFollowers(_ context.Context, _ domain.Actor, projectID, recordID string, _ domain.RecordPageQuery) (domain.RecordFollowerPage, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return s.followers, s.err
}

func (s *stubService) SetRecordFollower(_ context.Context, _ domain.Actor, projectID, recordID, memberID string, following bool) error {
	s.lastProjectID, s.lastRecordID, s.lastMemberID, s.lastFollowing = projectID, recordID, memberID, following
	return s.err
}

func (s *stubService) FollowedRecords(_ context.Context, _ domain.Actor, _ domain.FollowedRecordQuery) (domain.FollowedRecordPage, error) {
	return s.followed, s.err
}

func (s *stubService) UploadWorkItemAttachment(_ context.Context, _ domain.Actor, projectID, fileName string, content []byte) (domain.WorkItemAttachment, error) {
	s.lastProjectID, s.lastUploadName, s.lastUploadBytes = projectID, fileName, content
	return s.attachment, s.err
}

func (s *stubService) DownloadWorkItemAttachment(_ context.Context, _ domain.Actor, projectID, recordID, attachmentID string) (domain.WorkItemAttachment, []byte, error) {
	s.lastProjectID, s.lastRecordID, s.lastDownloadID = projectID, recordID, attachmentID
	return s.attachment, s.attachmentB, s.err
}

func (s *stubService) ProjectRoleDefaultBindings(_ context.Context, _ domain.Actor, projectID string) (domain.ProjectRoleDefaultBindings, error) {
	s.lastProjectID = projectID
	return s.bindings, s.err
}

func (s *stubService) ReplaceProjectRoleDefaultBindings(_ context.Context, _ domain.Actor, projectID string, input domain.ReplaceProjectRoleDefaultBindingsInput) (domain.ProjectRoleDefaultBindings, error) {
	s.lastProjectID, s.lastReplaceInput = projectID, input
	return s.bindings, s.err
}

func (s *stubService) ListRecordLinks(_ context.Context, _ domain.Actor, projectID, recordID string, input domain.RecordLinkQueryInput) (domain.RecordLinkPage, error) {
	s.lastProjectID, s.lastRecordID, s.lastLinkQuery = projectID, recordID, input
	return s.linkPage, s.err
}

func (s *stubService) CreateLink(_ context.Context, _ domain.Actor, projectID string, input domain.CreateLinkInput) (domain.Link, error) {
	s.lastProjectID, s.lastLink = projectID, input
	if s.link.RelationID != "" {
		return s.link, s.err
	}
	return input, s.err
}

func (s *stubService) DeleteLink(_ context.Context, _ domain.Actor, projectID string, link domain.Link) error {
	s.lastProjectID, s.lastLink = projectID, link
	return s.err
}

func (s *stubService) ReplaceLink(_ context.Context, _ domain.Actor, projectID, relationID string, input domain.ReplaceLinkInput, key string) (domain.Link, error) {
	s.lastProjectID, s.lastReplaceRel, s.lastReplaceLink, s.lastIdempotency = projectID, relationID, input, key
	return domain.Link{RelationID: relationID, SourceID: input.AnchorID, TargetID: input.ReplacementID}, s.err
}

func (s *stubService) ListRecordLinkCandidates(_ context.Context, _ domain.Actor, projectID, recordID string, input domain.RecordLinkCandidateQuery) (domain.RecordLinkCandidatePage, error) {
	s.lastProjectID, s.lastRecordID, s.lastCandQuery = projectID, recordID, input
	return s.candidatePage, s.err
}

func (s *stubService) LocalRelatedViewCreateOptions(_ context.Context, _ domain.Actor, projectID, recordID, viewID, sourceID string) (domain.RecordLinkViewCreateOptions, error) {
	s.lastProjectID, s.lastRecordID, s.lastViewID, s.lastSourceID = projectID, recordID, viewID, sourceID
	return s.createOptions, s.err
}

func (s *stubService) PreviewLocalRelatedViewAttach(_ context.Context, _ domain.Actor, projectID, recordID string, guard domain.RecordLinkViewAttachGuard, ids []string) (domain.RelatedViewAttachPreview, error) {
	s.lastProjectID, s.lastRecordID, s.lastAttachGuard, s.lastAttachIDs = projectID, recordID, guard, ids
	return s.attachPreview, s.err
}

func (s *stubService) ConfirmLocalRelatedViewAttach(_ context.Context, _ domain.Actor, projectID, recordID string, guard domain.RecordLinkViewAttachGuard, ids []string, hash string) ([]domain.Link, error) {
	s.lastProjectID, s.lastRecordID, s.lastAttachGuard, s.lastAttachIDs, s.lastPreviewHash = projectID, recordID, guard, ids, hash
	links := make([]domain.Link, len(ids))
	for i := range links {
		links[i] = domain.Link{RelationID: "rel", SourceID: recordID, TargetID: ids[i]}
	}
	return links, s.err
}

func (s *stubService) CreateRecordLinkFromView(_ context.Context, _ domain.Actor, projectID, anchorID string, input domain.CreateRecordLinkFromViewInput) (domain.Link, error) {
	s.lastProjectID, s.lastRecordID, s.lastViewLinkInput = projectID, anchorID, input
	return domain.Link{RelationID: "rel", SourceID: anchorID, TargetID: input.RecordID}, s.err
}

func (s *stubService) BatchCreateRecordLinksFromView(_ context.Context, _ domain.Actor, projectID, recordID string, guard domain.RecordLinkViewAttachGuard, ids []string) ([]domain.Link, error) {
	s.lastProjectID, s.lastRecordID, s.lastAttachGuard, s.lastAttachIDs = projectID, recordID, guard, ids
	links := make([]domain.Link, len(ids))
	for i := range links {
		links[i] = domain.Link{RelationID: "rel", SourceID: recordID, TargetID: ids[i]}
	}
	return links, s.err
}

func (s *stubService) ReadRecordRelatedView(_ context.Context, _ domain.Actor, projectID, recordID, viewID string, _ domain.RecordPageQuery) (domain.RecordRelatedViewPage, error) {
	s.lastProjectID, s.lastRecordID, s.lastViewID = projectID, recordID, viewID
	return s.relatedPage, s.err
}

func (s *stubService) QueryRecordRelatedView(_ context.Context, _ domain.Actor, projectID, recordID, viewID string, input domain.RecordRelatedViewQuery) (domain.RecordRelatedViewPage, error) {
	s.lastProjectID, s.lastRecordID, s.lastViewID, s.lastRelatedQuery = projectID, recordID, viewID, input
	return s.relatedPage, s.err
}

func (s *stubService) MyWork(_ context.Context, _ domain.Actor, input domain.MyWorkQuery) (domain.MyWorkPage, error) {
	s.lastMyWorkQuery = input
	return s.myWorkPage, s.err
}

func (s *stubService) Workspace(_ context.Context, _ domain.Actor, projectID string) (domain.Workspace, error) {
	s.lastProjectID = projectID
	return s.workspace, s.err
}

func (s *stubService) Record(_ context.Context, _ domain.Actor, projectID, recordID string) (domain.Record, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return s.record, s.err
}

func (s *stubService) ProjectRecordSchema(_ context.Context, _ domain.Actor, projectID string) (domain.ProjectRecordSchema, error) {
	s.lastProjectID = projectID
	return s.schema, s.err
}

func (s *stubService) CreateRecordForm(_ context.Context, _ domain.Actor, projectID, typeID string) (domain.RecordForm, error) {
	s.lastProjectID, s.lastTypeID = projectID, typeID
	return s.form, s.err
}

func (s *stubService) RecordDetailForm(_ context.Context, _ domain.Actor, projectID, recordID string) (domain.RecordForm, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return s.form, s.err
}

func (s *stubService) RecordRollups(_ context.Context, _ domain.Actor, projectID, recordID string) (domain.RecordRollups, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return s.rollups, s.err
}

func (s *stubService) ArchivedRecords(_ context.Context, _ domain.Actor, projectID string, input domain.RecordPageQuery) (domain.ArchivedRecordPage, error) {
	s.lastProjectID, s.lastPageQuery = projectID, input
	return s.archivedPage, s.err
}

func (s *stubService) RecordHistory(_ context.Context, _ domain.Actor, projectID, recordID string, input domain.RecordPageQuery) (domain.RecordHistoryPage, error) {
	s.lastProjectID, s.lastRecordID, s.lastPageQuery = projectID, recordID, input
	return s.historyPage, s.err
}

func (s *stubService) CreateWorkItem(_ context.Context, _ domain.Actor, projectID string, _ domain.CreateWorkItemInput, key string) (domain.Record, error) {
	s.lastProjectID, s.lastIdempotency = projectID, key
	return s.record, s.err
}

func (s *stubService) UpdateWorkItem(_ context.Context, _ domain.Actor, projectID, recordID string, _ domain.UpdateWorkItemInput) (domain.Record, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return s.record, s.err
}

func (s *stubService) SetRecordArchived(_ context.Context, _ domain.Actor, projectID, recordID string, _ domain.WorkItemRevision, _ bool) (domain.Record, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return s.record, s.err
}

func (s *stubService) DeleteRecord(_ context.Context, _ domain.Actor, projectID, recordID string, _ domain.WorkItemRevision) error {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return s.err
}

func (s *stubService) RecordRecycleBin(_ context.Context, _ domain.Actor, projectID string, input domain.RecordPageQuery) (domain.RecordRecycleBinPage, error) {
	s.lastProjectID, s.lastPageQuery = projectID, input
	return domain.RecordRecycleBinPage{}, s.err
}

func (s *stubService) RestoreRecordFromRecycleBin(_ context.Context, _ domain.Actor, projectID, recordID string, rev domain.WorkItemRevision) (domain.RecordRecycleBinEntry, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return domain.RecordRecycleBinEntry{ID: recordID, Revision: rev}, s.err
}

func (s *stubService) PreviewRecordBatchUpdate(_ context.Context, _ domain.Actor, projectID string, _ domain.RecordBatchUpdateInput) (domain.RecordBatchUpdatePreview, error) {
	s.lastProjectID = projectID
	return domain.RecordBatchUpdatePreview{CanApply: true}, s.err
}

func (s *stubService) ApplyRecordBatchUpdate(_ context.Context, _ domain.Actor, projectID string, input domain.RecordBatchUpdateInput) (domain.WorkItemBatchResult, error) {
	s.lastProjectID, s.lastIdempotency = projectID, input.IdempotencyKey
	return domain.WorkItemBatchResult{ConfigRevision: input.ExpectedConfigRevision}, s.err
}

func (s *stubService) PreviewRecordBatchTransition(_ context.Context, _ domain.Actor, projectID string, _ domain.RecordBatchTransitionInput) (domain.RecordBatchUpdatePreview, error) {
	s.lastProjectID = projectID
	return domain.RecordBatchUpdatePreview{CanApply: true}, s.err
}

func (s *stubService) ApplyRecordBatchTransition(_ context.Context, _ domain.Actor, projectID string, input domain.RecordBatchTransitionInput) (domain.WorkItemBatchResult, error) {
	s.lastProjectID, s.lastIdempotency = projectID, input.IdempotencyKey
	return domain.WorkItemBatchResult{ConfigRevision: input.ExpectedConfigRevision}, s.err
}

func (s *stubService) PreviewRecordBatchLifecycle(_ context.Context, _ domain.Actor, projectID string, input domain.RecordBatchLifecycleInput) (domain.RecordBatchLifecyclePreview, error) {
	s.lastProjectID = projectID
	return domain.RecordBatchLifecyclePreview{Action: input.Action, CanApply: true}, s.err
}

func (s *stubService) ApplyRecordBatchLifecycle(_ context.Context, _ domain.Actor, projectID string, input domain.RecordBatchLifecycleInput) (domain.RecordBatchLifecycleResult, error) {
	s.lastProjectID, s.lastIdempotency = projectID, input.IdempotencyKey
	return domain.RecordBatchLifecycleResult{Action: input.Action, ConfigRevision: input.ExpectedConfigRevision}, s.err
}

func (s *stubService) PreviewRecordNodeIntentBatch(_ context.Context, _ domain.Actor, projectID string, _ domain.RecordBatchNodeActionInput) (domain.RecordBatchUpdatePreview, error) {
	s.lastProjectID = projectID
	return domain.RecordBatchUpdatePreview{CanApply: true}, s.err
}

func (s *stubService) EnqueueRecordNodeIntentBatch(_ context.Context, _ domain.Actor, projectID string, input domain.RecordBatchNodeActionInput) (domain.RecordNodeIntentReceipt, error) {
	s.lastProjectID, s.lastIdempotency = projectID, input.IdempotencyKey
	return domain.RecordNodeIntentReceipt{ID: "intent-batch"}, s.err
}

func (s *stubService) RecordNodeSubmissionFlow(_ context.Context, _ domain.Actor, projectID, recordID string) (domain.RecordNodeFlow, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return domain.RecordNodeFlow{}, s.err
}

func (s *stubService) EnqueueRecordNodeIntent(_ context.Context, _ domain.Actor, projectID, recordID, _, key string, _ domain.RecordNodeActionInput) (domain.RecordNodeIntentReceipt, error) {
	s.lastProjectID, s.lastRecordID, s.lastIdempotency = projectID, recordID, key
	return domain.RecordNodeIntentReceipt{ID: "intent-1"}, s.err
}

func (s *stubService) EnqueueRecordNodeNotificationIntent(_ context.Context, _ domain.Actor, projectID, recordID, _, key, _ string, _ domain.RecordNodeActionInput) (domain.RecordNodeIntentReceipt, error) {
	s.lastProjectID, s.lastRecordID, s.lastIdempotency = projectID, recordID, key
	return domain.RecordNodeIntentReceipt{ID: "intent-notif"}, s.err
}

func (s *stubService) WithdrawRecordNodeIntent(_ context.Context, _ domain.Actor, projectID, id string) (domain.RecordNodeIntentReceipt, error) {
	s.lastProjectID = projectID
	return domain.RecordNodeIntentReceipt{ID: id}, s.err
}

func (s *stubService) SetRecordNodeAssignees(_ context.Context, _ domain.Actor, projectID, recordID, _ string, _ domain.SetRecordNodeAssigneesInput) (domain.RecordNodeFlow, error) {
	s.lastProjectID, s.lastRecordID = projectID, recordID
	return domain.RecordNodeFlow{}, s.err
}

func (s *stubService) PreviewRecordWorkflowMigration(_ context.Context, _ domain.Actor, projectID string, _ domain.RecordWorkflowMigrationInput) (domain.RecordWorkflowMigrationPreview, error) {
	s.lastProjectID = projectID
	return domain.RecordWorkflowMigrationPreview{CanApply: true}, s.err
}

func (s *stubService) ApplyRecordWorkflowMigration(_ context.Context, _ domain.Actor, projectID string, _ domain.RecordWorkflowMigrationInput, _ string) (domain.RecordWorkflowMigrationResult, error) {
	s.lastProjectID = projectID
	return domain.RecordWorkflowMigrationResult{Items: []domain.Record{s.record}}, s.err
}

type stubCrossSpaceAttach struct {
	preview crossspacekit.RelatedViewAttachPreview
	links   []crossspacekit.CrossSpaceRecordLink
	err     error
	called  string
	hash    string
}

func (s *stubCrossSpaceAttach) Preview(_ kratoshttp.Context, _ domain.Actor, _, _ string, _ crossspacekit.CrossSpaceRelatedViewGuard, _ []crossspacekit.RelatedViewAttachTarget) (crossspacekit.RelatedViewAttachPreview, error) {
	s.called = "preview"
	return s.preview, s.err
}

func (s *stubCrossSpaceAttach) Attach(_ kratoshttp.Context, _ domain.Actor, _, _ string, _ crossspacekit.CrossSpaceRelatedViewGuard, _ []crossspacekit.RelatedViewAttachTarget, previewHash string) ([]crossspacekit.CrossSpaceRecordLink, error) {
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
		ReadRecordPage: func(_ kratoshttp.Context) (domain.RecordPageQuery, bool) {
			return domain.RecordPageQuery{}, true
		},
		ReadRecordPageValues: func(_ kratoshttp.Context, values url.Values, _ int) (domain.RecordPageQuery, bool) {
			return domain.RecordPageQuery{Cursor: values.Get("cursor")}, true
		},
		ReadRecycleBinPage: func(_ kratoshttp.Context) (domain.RecordPageQuery, bool) {
			return domain.RecordPageQuery{}, true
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

func testActor(t *testing.T) domain.Actor {
	t.Helper()
	subject, err := authz.NewMemberSubject("tenant-a", "member-a")
	if err != nil {
		t.Fatal(err)
	}
	return domain.Actor{Subject: subject, RequestID: "req-1"}
}

func newTestServer(t *testing.T, svc Service, actor domain.Actor) *kratoshttp.Server {
	t.Helper()
	srv := kratoshttp.NewServer()
	root := srv.Route("/")
	h := NewHandler(svc, testHooks())
	bind := func(method, path string, fn func(kratoshttp.Context, domain.Actor) error) {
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
	bind(http.MethodPost, "/api/v1/projects/{projectId}/attachments", h.UploadWorkItemAttachment)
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
	return srv
}

func TestWorkItemHandlerRoutesAndValidation(t *testing.T) {
	actor := testActor(t)
	stub := &stubService{
		comment:     domain.RecordComment{ID: "019b76da-a803-7a87-858d-000000000001", Body: "ok", Revision: 1},
		attachment:  domain.WorkItemAttachment{ID: "att-1", FileName: "spec.txt", SizeBytes: 4},
		attachmentB: []byte("data"),
		bindings:    domain.ProjectRoleDefaultBindings{Revision: 1, Keys: []string{"qa"}, Bindings: []domain.ProjectRoleDefaultBinding{}},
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

	t.Run("download attachment sets content-disposition and nosniff", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/p1/records/r1/attachments/att-1", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("X-Content-Type-Options") != "nosniff" ||
			!strings.Contains(rec.Header().Get("Content-Disposition"), "spec.txt") || !bytes.Equal(rec.Body.Bytes(), []byte("data")) {
			t.Fatalf("unexpected download response %d headers=%v body=%q", rec.Code, rec.Header(), rec.Body.String())
		}
	})

	t.Run("upload attachment rejects unsupported media type", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/attachments?fileName=a.txt", strings.NewReader("abc"))
		req.Header.Set("Content-Type", "text/plain")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("expected 415, got %d body=%s", rec.Code, rec.Body.String())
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
		stub.linkPage = domain.RecordLinkPage{ConfigRevision: 3, Items: []domain.RecordLinkItem{}}
		stub.candidatePage = domain.RecordLinkCandidatePage{ConfigRevision: 3, SourceID: "src1", FormID: "f1", AnchorRevision: rev, Items: []domain.RecordLinkCandidate{{ID: dstID, Title: "Peer"}}}
		stub.createOptions = domain.RecordLinkViewCreateOptions{TypeID: "bug", ExpectedConfigRevision: 3}
		stub.attachPreview = domain.RelatedViewAttachPreview{PreviewHash: strings.Repeat("a", 64)}
		stub.relatedPage = domain.RecordRelatedViewPage{Name: "Related", FormID: "f1", AnchorRevision: rev, ConfigRevision: 3}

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
			preview: crossspacekit.RelatedViewAttachPreview{PreviewHash: strings.Repeat("b", 64)},
			links:   []crossspacekit.CrossSpaceRecordLink{{ID: "cl-1", RelationID: "rel"}},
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
		const rev = domain.WorkItemRevision("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
		readStub := &stubService{
			workspace:    domain.Workspace{Role: "editor", ConfigRevision: 3},
			record:       domain.Record{ID: recID, Title: "Spec", WorkItemRevision: rev},
			schema:       domain.ProjectRecordSchema{ConfigRevision: 5, Types: []domain.RecordSchemaType{}},
			form:         domain.RecordForm{TypeID: "task", Context: "create", ConfigRevision: 5},
			rollups:      domain.RecordRollups{RecordID: recID, ConfigRevision: 5, Items: []domain.RecordRollupItem{}},
			archivedPage: domain.ArchivedRecordPage{Items: []domain.Record{{ID: recID, Title: "Old", WorkItemRevision: rev}}, NextCursor: "next"},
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
		rev := domain.WorkItemRevision(strings.Repeat("b", 64))
		nodeRev := domain.RecordNodeRevision(strings.Repeat("c", 64))
		hash := strings.Repeat("d", 64)
		wStub := &stubService{record: domain.Record{ID: recID, Title: "Item", WorkItemRevision: rev}}
		wSrv := kratoshttp.NewServer()
		h := NewHandler(wStub, testHooks())
		r := wSrv.Route("/")
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records", func(ctx kratoshttp.Context) error { return h.CreateWorkItem(ctx, actor) })
		r.Handle(http.MethodPatch, "/open/v1/projects/{projectId}/records/{recordId}", func(ctx kratoshttp.Context) error { return h.UpdateWorkItem(ctx, actor) })
		r.Handle(http.MethodDelete, "/open/v1/projects/{projectId}/records/{recordId}", func(ctx kratoshttp.Context) error { return h.DeleteRecord(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:archive", func(ctx kratoshttp.Context) error { return h.ArchiveRecord(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:restore", func(ctx kratoshttp.Context) error { return h.RestoreArchivedRecord(ctx, actor) })
		r.Handle(http.MethodGet, "/open/v1/projects/{projectId}/record-recycle-bin", func(ctx kratoshttp.Context) error { return h.RecordRecycleBin(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/record-recycle-bin/{recordId}:restore", func(ctx kratoshttp.Context) error { return h.RestoreRecordFromRecycleBin(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-update:preview", func(ctx kratoshttp.Context) error { return h.PreviewRecordBatchUpdate(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-update:apply", func(ctx kratoshttp.Context) error { return h.ApplyRecordBatchUpdate(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-transition:preview", func(ctx kratoshttp.Context) error { return h.PreviewRecordBatchTransition(ctx, actor) })
		r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/batch-transition:apply", func(ctx kratoshttp.Context) error { return h.ApplyRecordBatchTransition(ctx, actor) })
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
	})

	_ = workitemkit.MaxRecordCommentBodyBytes
}

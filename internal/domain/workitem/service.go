// Package workitem implements the workitem bounded context, owning
// record_comments, record_comment_mentions, record_followers,
// record_file_bindings, project_role_default_binding_members,
// project_role_default_binding_revisions, record_links, and idempotency_keys.
package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"time"

	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/definitioncontract"
	"ones.local/backend/internal/contracts/notificationcontract"
	"ones.local/backend/internal/contracts/reviewcontract"
	"ones.local/backend/internal/contracts/searchcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/kernel/events"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/files"
	"ones.local/backend/internal/platform/filestore"
	"ones.local/backend/internal/platform/validate"
)

const (
	MaxRecordCommentBodyBytes   = workitemcontract.MaxRecordCommentBodyBytes
	MaxRecordCommentMentions    = workitemcontract.MaxRecordCommentMentions
	MaxRelatedViewAttachTargets = workitemcontract.MaxRelatedViewAttachTargets
)

type (
	Actor                                  = workitemcontract.Actor
	RecordPageQuery                        = workitemcontract.RecordPageQuery
	Member                                 = workitemcontract.Member
	RecordComment                          = workitemcontract.RecordComment
	RecordCommentPage                      = workitemcontract.RecordCommentPage
	CreateRecordCommentInput               = workitemcontract.CreateRecordCommentInput
	UpdateRecordCommentInput               = workitemcontract.UpdateRecordCommentInput
	RecordCommentMentionEventData          = workitemcontract.RecordCommentMentionEventData
	RecordFollower                         = workitemcontract.RecordFollower
	RecordFollowerPage                     = workitemcontract.RecordFollowerPage
	FollowedRecordQuery                    = workitemcontract.FollowedRecordQuery
	FollowedRecord                         = workitemcontract.FollowedRecord
	FollowedRecordPage                     = workitemcontract.FollowedRecordPage
	WorkItemAttachment                     = workitemcontract.WorkItemAttachment
	ProjectRoleDefaultBinding              = workitemcontract.ProjectRoleDefaultBinding
	ProjectRoleDefaultBindings             = workitemcontract.ProjectRoleDefaultBindings
	ReplaceProjectRoleDefaultBindingsInput = workitemcontract.ReplaceProjectRoleDefaultBindingsInput
	ProjectEventResource                   = workitemcontract.ProjectEventResource
	ProjectEventWriter                     = workitemcontract.ProjectEventWriter
	ProjectEventWriterFunc                 = workitemcontract.ProjectEventWriterFunc
	WorkItemRevision                       = workitemcontract.WorkItemRevision
	Link                                   = workitemcontract.Link
	CreateLinkInput                        = workitemcontract.CreateLinkInput
	CreateRecordInitialLink                = workitemcontract.CreateRecordInitialLink
	RecordFormWorkflow                     = workitemcontract.RecordFormWorkflow
	ReplaceLinkInput                       = workitemcontract.ReplaceLinkInput
	RecordLinkEndpoint                     = workitemcontract.RecordLinkEndpoint
	RecordLinkViewColumn                   = workitemcontract.RecordLinkViewColumn
	RecordLinkViewField                    = workitemcontract.RecordLinkViewField
	RecordLinkQueryInput                   = workitemcontract.RecordLinkQueryInput
	RecordLinkItem                         = workitemcontract.RecordLinkItem
	RecordLinkPage                         = workitemcontract.RecordLinkPage
	RecordLinkCandidateQuery               = workitemcontract.RecordLinkCandidateQuery
	RecordLinkCandidate                    = workitemcontract.RecordLinkCandidate
	RecordLinkCandidatePage                = workitemcontract.RecordLinkCandidatePage
	RecordLinkViewAttachGuard              = workitemcontract.RecordLinkViewAttachGuard
	CreateRecordLinkFromViewInput          = workitemcontract.CreateRecordLinkFromViewInput
	RecordLinkViewCreateOptions            = workitemcontract.RecordLinkViewCreateOptions
	RelatedViewAttachTarget                = workitemcontract.RelatedViewAttachTarget
	RelatedViewAttachPreview               = workitemcontract.RelatedViewAttachPreview
	RelatedViewAttachPreviewItem           = workitemcontract.RelatedViewAttachPreviewItem
	RelatedViewFieldAdjustment             = workitemcontract.RelatedViewFieldAdjustment
	RecordQueryFilter                      = workitemcontract.RecordQueryFilter
	RecordRelatedViewOperations            = workitemcontract.RecordRelatedViewOperations
	RecordRelatedViewSettings              = workitemcontract.RecordRelatedViewSettings
	RecordRelatedViewColumn                = workitemcontract.RecordRelatedViewColumn
	RecordRelatedViewItem                  = workitemcontract.RecordRelatedViewItem
	RecordRelatedViewPage                  = workitemcontract.RecordRelatedViewPage
	RecordRelatedViewQuery                 = workitemcontract.RecordRelatedViewQuery
	RecordTreeQuery                        = workitemcontract.RecordTreeQuery
	RecordTreePage                         = workitemcontract.RecordTreePage
	RecordTreeRow                          = workitemcontract.RecordTreeRow
	WorkItemQuerySnapshot                  = workitemcontract.WorkItemQuerySnapshot
	RecordValuesUpdateInput                = workitemcontract.UpdateRecordTxInput
	DetailTreeQueryInput                   = workitemcontract.DetailTreeQueryInput
	LinkCollaborators                      = workitemcontract.LinkCollaborators
	PlanningHooks                          = workitemcontract.PlanningHooks
	Schedule                               = workitemcontract.Schedule
	RecordHierarchyParent                  = workitemcontract.RecordHierarchyParent
	CreatedTaskTemplateApplication         = workitemcontract.CreatedTaskTemplateApplication
	Record                                 = workitemcontract.Record
	WorkItemSnapshot                       = workitemcontract.WorkItemSnapshot
	Workspace                              = workitemcontract.Workspace
	MyWorkQuery                            = workitemcontract.MyWorkQuery
	MyWorkItem                             = workitemcontract.MyWorkItem
	MyWorkPage                             = workitemcontract.MyWorkPage
	ProjectRecordSchema                    = workitemcontract.ProjectRecordSchema
	RecordSchemaType                       = workitemcontract.RecordSchemaType
	RecordSchemaWorkflow                   = workitemcontract.RecordSchemaWorkflow
	RecordForm                             = workitemcontract.RecordForm
	RecordBusinessLineCreateForm           = workitemcontract.RecordBusinessLineCreateForm
	RecordFormField                        = workitemcontract.RecordFormField
	RecordFormCrossSpaceField              = workitemcontract.RecordFormCrossSpaceField
	RecordRoleAppearanceOption             = workitemcontract.RecordRoleAppearanceOption
	RecordDetailLayout                     = workitemcontract.RecordDetailLayout
	RecordDetailTab                        = workitemcontract.RecordDetailTab
	RecordDetailRelatedView                = workitemcontract.RecordDetailRelatedView
	RecordDetailRelatedViewSource          = workitemcontract.RecordDetailRelatedViewSource
	RecordDetailRelatedViewColumn          = workitemcontract.RecordDetailRelatedViewColumn
	RecordRollups                          = workitemcontract.RecordRollups
	RecordRollupItem                       = workitemcontract.RecordRollupItem
	ArchivedRecordPage                     = workitemcontract.ArchivedRecordPage
	RecordHistoryChange                    = workitemcontract.RecordHistoryChange
	RecordHistoryActor                     = workitemcontract.RecordHistoryActor
	RecordHistoryEntry                     = workitemcontract.RecordHistoryEntry
	RecordHistoryPage                      = workitemcontract.RecordHistoryPage
)

var (
	ValidRecordCommentID            = workitemcontract.ValidRecordCommentID
	ValidWorkItemID                 = workitemcontract.ValidWorkItemID
	ValidateRecordCommentMentionIDs = workitemcontract.ValidateRecordCommentMentionIDs
)

var configIdentifier = validate.ConfigIdentifierPattern

type scanner = platformdb.RowScanner

// Option configures optional dependencies on a workitem Service.
type Option func(*Service)

// WithSearchWriter connects comment create/update/delete indexing directly to domain/search.
func WithSearchWriter(writer searchcontract.Writer) Option {
	return func(s *Service) { s.searchWriter = writer }
}

// WithProjectEvents connects project-scoped audit, outbox, and follower/mention
// notification side effects inside the caller's write transaction.
func WithProjectEvents(writer workitemcontract.ProjectEventWriter) Option {
	return func(s *Service) { s.projectEvents = writer }
}

// WithLinkCollaborators connects narrow transaction-bound hooks for unextracted
// plan deliverable publication checks and detail-tree queries.
func WithLinkCollaborators(collaborators workitemcontract.LinkCollaborators) Option {
	return func(s *Service) { s.linkCollaborators = collaborators }
}

// WithRecordFlowWriter connects project_record_flows pinning directly to domain/definition.
func WithRecordFlowWriter(writer definitioncontract.ProjectRecordFlowWriter) Option {
	return func(s *Service) { s.recordFlowWriter = writer }
}

// WithReviewWriter connects review issue gate queries directly to domain/review.
func WithReviewWriter(writer reviewcontract.Writer) Option {
	return func(s *Service) { s.reviewWriter = writer }
}

// WithCrossSpaceHooks connects cross-space initial link writes directly to domain/crossspace.
func WithCrossSpaceHooks(hooks crossspacecontract.Hooks) Option {
	return func(s *Service) { s.crossSpaceHooks = hooks }
}

// WithPlanningHooks connects the 5 narrow cross-domain write hooks pointing to
// unextracted planning (tasks, pending cross-project date rules, node preset
// dependencies, deleted-record plan cleanup, and plan deliverables/schedules).
func WithPlanningHooks(hooks workitemcontract.PlanningHooks) Option {
	return func(s *Service) { s.planningHooks = hooks }
}

// WithNotificationIntentReader connects member notification action-token
// verification directly to domain/notification's read-only transaction checks.
func WithNotificationIntentReader(reader workitemcontract.NotificationIntentReader) Option {
	return func(s *Service) { s.notificationIntent = reader }
}

// WithNotificationWriter connects in-transaction work-item notifications
// (such as notifying submitters when a pending cosign confirmation is invalidated).
func WithNotificationWriter(writer notificationcontract.Writer) Option {
	return func(s *Service) { s.notifications = writer }
}

// WithFileLimits supplies the deployment's upload and project limits.
func WithFileLimits(limits files.Limits) Option {
	return func(s *Service) { s.fileLimits = limits }
}

// WithFileStore connects attachment metadata to its external object store.
func WithFileStore(store filestore.Store) Option {
	return func(s *Service) { s.files = store }
}

// Service owns work-item core writes, lifecycle/recycle bin, batch commands,
// node flow execution & intents, workflow migration, collaboration (comments,
// @-mentions, followers), project attachments, project role default bindings,
// record links, and local related views.
type Service struct {
	recordWrites       RecordWriteCollaborators
	recordCreation     RecordCreationCommand
	tx                 *platformdb.TxManager
	searchWriter       searchcontract.Writer
	recordFlowWriter   definitioncontract.ProjectRecordFlowWriter
	reviewWriter       reviewcontract.Writer
	crossSpaceHooks    crossspacecontract.Hooks
	projectEvents      workitemcontract.ProjectEventWriter
	linkCollaborators  workitemcontract.LinkCollaborators
	planningHooks      workitemcontract.PlanningHooks
	notificationIntent workitemcontract.NotificationIntentReader
	notifications      notificationcontract.Writer
	files              filestore.Store
	fileLimits         files.Limits
}

// NewService constructs a workitem Service backed by tx and options.
func NewService(tx *platformdb.TxManager, writes RecordWriteCollaborators, opts ...Option) *Service {
	svc := &Service{tx: tx, recordWrites: writes}
	for _, opt := range opts {
		if opt != nil {
			opt(svc)
		}
	}
	return svc
}

// Writer returns the transaction-bound write contracts owned by workitem for
// injection into legacy Store and cross-domain collaborators.
func Writer(writes RecordWriteCollaborators) workitemcontract.Writer {
	return workitemcontract.Writer{
		AttachmentClaims:         attachmentClaimWriter{},
		RoleDefaultBindings:      roleDefaultBindingsWriter{},
		Links:                    linkWriter{},
		RecordCommands:           recordCommandWriter{effects: writes},
		RecordLifecycle:          recordLifecycleWriter{effects: writes},
		RecordNumbering:          recordNumberingWriter{},
		IdempotencyReceipts:      idempotencyReceiptWriter{},
		RecordAssignments:        recordAssignmentWriter{},
		RecordNodes:              recordNodeWriter{nodeStarts: writes.NodeStarts},
		RecordNodeReads:          NodeReader(writes.NodeStarts),
		RecordNodeIntents:        recordNodeIntentWriter{},
		RecordWorkflowMigrations: recordWorkflowMigrationWriter{effects: writes},
	}
}

// Writer returns the workitem domain's write contracts bound to this Service's
// transactional record pipeline.
func (s *Service) Writer() workitemcontract.Writer {
	w := Writer(s.recordWrites)
	w.RecordPipeline = s.Pipeline()
	return w
}

// Pipeline returns the L2 RecordPipeline backed directly by this Service.
func (s *Service) Pipeline() workitemcontract.RecordPipeline {
	return recordPipelineAdapter{service: s}
}

// ProjectRoleDefaultCollaborator returns the definition publication collaborator
// that validates and prunes work-item project role default bindings.
func ProjectRoleDefaultCollaborator() configmodel.ProjectRoleDefaultCollaborator {
	return roleDefaultBindingsWriter{}
}

func (s *Service) appendProjectEvent(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType string, resource ProjectEventResource, data any) error {
	return s.appendProjectEventWithChanges(ctx, tx, actor, projectID, eventType, resource, data, nil, nil)
}

func (s *Service) appendProjectEventWithChanges(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType string,
	resource ProjectEventResource, data any, changes []RecordHistoryChange, syncAudit workitemcontract.CrossSpaceEventAudit,
) error {
	if s.projectEvents == nil {
		return nil
	}
	if extended, ok := s.projectEvents.(workitemcontract.ProjectEventWriterWithChanges); ok {
		return extended.AppendProjectEventWithChanges(ctx, tx, actor, projectID, eventType, resource, data, changes, syncAudit)
	}
	return s.projectEvents.AppendProjectEvent(ctx, tx, actor, projectID, eventType, resource, data)
}

func recordResource(record Record) ProjectEventResource {
	return ProjectEventResource{Type: "work_item", ID: record.ID, Revision: record.Revision}
}

func (s *Service) syncRecordSearchText(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record Record, titleChanged bool, fieldIDs []string) error {
	writer := s.searchWriter
	if writer == nil {
		writer = searchcontract.WriterFrom(ctx)
	}
	if writer == nil {
		return nil
	}
	return writer.SyncRecordText(ctx, tx, tenantID, projectID, searchcontract.RecordTextInput{
		ID: record.ID, TypeID: record.TypeID, Title: record.Title, Values: record.Values,
	}, titleChanged, fieldIDs)
}

func (s *Service) removeRecordSearchDocuments(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordIDs []string) error {
	writer := s.searchWriter
	if writer == nil {
		writer = searchcontract.WriterFrom(ctx)
	}
	if writer == nil {
		return nil
	}
	return writer.RemoveRecordDocuments(ctx, tx, tenantID, projectID, recordIDs)
}

func (s *Service) syncRecordSearchDocumentsBatch(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordIDs []string) error {
	writer := s.searchWriter
	if writer == nil {
		writer = searchcontract.WriterFrom(ctx)
	}
	if writer == nil {
		return nil
	}
	return writer.SyncRecordDocumentsBatch(ctx, tx, tenantID, projectID, recordIDs)
}

func (s *Service) pinRecordFlowTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64, typeID, flowKey string, snapshot []byte) error {
	writer := s.recordFlowWriter
	if writer == nil {
		writer = definitioncontract.ProjectRecordFlowWriterFrom(ctx)
	}
	if writer == nil {
		return errs.Invalid("missing_record_flow_writer", "workitem record flow writer is not configured")
	}
	return writer.PinRecordFlow(ctx, tx, tenantID, projectID, configRevision, typeID, flowKey, snapshot)
}

func (s *Service) crossSpaceHooksFor(ctx context.Context) crossspacecontract.Hooks {
	if hooks := crossspacecontract.HooksFrom(ctx); hooks.Writer.WriteInitialLinks != nil || hooks.OnProjectEvent != nil {
		return hooks
	}
	return s.crossSpaceHooks
}

func (s *Service) reviewWriterFor(ctx context.Context) reviewcontract.Writer {
	if w := reviewcontract.WriterFrom(ctx); w.ClosedIssueSources != nil || w.HasOpenReviewIssues != nil || w.MoveReviewIssueGates != nil {
		return w
	}
	return s.reviewWriter
}

func (s *Service) appendLinkEvent(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType string, link Link) error {
	resource := ProjectEventResource{
		Type: "record_link",
		ID:   events.RecordLinkResourceID(actor.TenantID(), projectID, link.RelationID, link.SourceID, link.TargetID),
	}
	return s.appendProjectEvent(ctx, tx, actor, projectID, eventType, resource, link)
}

func (s *Service) requireDeliverableLinkPublication(ctx context.Context, access recordAccess, revision int64, link Link) error {
	if access.admin || s.linkCollaborators.RequireDeliverableLinkPublication == nil {
		return nil
	}
	return s.linkCollaborators.RequireDeliverableLinkPublication(ctx, access.tx, access.actor, access.projectID, access.admin, revision, link)
}

func (s *Service) writeProject(ctx context.Context, actor Actor, projectID, applicationScope string, fn func(*sql.Tx, int64) error) error {
	return s.writeProjectWithTenantGuard(ctx, actor, projectID, applicationScope, false, fn)
}

func (s *Service) syncRecordCommentSearchDocument(ctx context.Context, tx *sql.Tx, tenantID, projectID string, comment RecordComment) error {
	if s.searchWriter == nil {
		return nil
	}
	return s.searchWriter.SyncRecordComment(ctx, tx, tenantID, projectID, searchcontract.RecordCommentInput{
		RecordID:  comment.RecordID,
		CommentID: comment.ID,
		Body:      comment.Body,
	})
}

func (s *Service) removeRecordCommentSearchDocument(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, commentID string) error {
	if s.searchWriter == nil {
		return nil
	}
	return s.searchWriter.SyncRecordComment(ctx, tx, tenantID, projectID, searchcontract.RecordCommentInput{
		RecordID:  recordID,
		CommentID: commentID,
		Body:      "",
	})
}

func invalid(code, message string) error   { return errs.Invalid(code, message) }
func missing(code, message string) error   { return errs.NotFound(code, message) }
func conflict(code, message string) error  { return errs.Conflict(code, message) }
func forbidden(code, message string) error { return errs.Forbidden(code, message) }

func applicationOperationForbidden() error {
	return forbidden("application_operation_forbidden", "应用身份不能执行此操作")
}

func invalidApplicationToken() error {
	return errs.Unauthorized("invalid_token", "应用访问令牌无效或已过期")
}

func invisibleRecord() error {
	return missing("record_not_found", "工作项不存在或无法访问")
}

func sliceOrEmpty[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

func recordPageLimit(limit int) (int, error) {
	if limit == 0 {
		return 50, nil
	}
	if limit < 1 || limit > 100 {
		return 0, invalid("invalid_limit", "每页工作项数量须为 1 至 100")
	}
	return limit, nil
}

func recordQueryChecksum(raw []byte) string {
	checksum := sha256.Sum256(raw)
	return base64.RawURLEncoding.EncodeToString(checksum[:])
}

type recordHistoryPosition struct {
	Scope string     `json:"scope"`
	At    *time.Time `json:"at"`
	ID    string     `json:"id"`
}

func decodeRecordHistoryPosition(cursor, scope string) (recordHistoryPosition, error) {
	if cursor == "" {
		return recordHistoryPosition{}, nil
	}
	invalidCursor := invalid("invalid_cursor", "工作项动态分页标识无效")
	if len(cursor) > 512 {
		return recordHistoryPosition{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return recordHistoryPosition{}, invalidCursor
	}
	var position recordHistoryPosition
	if err := json.Unmarshal(raw, &position); err != nil || position.Scope != scope || position.At == nil || position.At.IsZero() ||
		!configIdentifier.MatchString(position.ID) {
		return recordHistoryPosition{}, invalidCursor
	}
	return position, nil
}

func myWorkPosition(cursor string) (string, string, error) {
	if cursor == "" {
		return "", "", nil
	}
	if len(cursor) > 512 {
		return "", "", invalid("invalid_cursor", "待办分页标识无效")
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", "", invalid("invalid_cursor", "待办分页标识无效")
	}
	var position []string
	if err := json.Unmarshal(raw, &position); err != nil || len(position) != 2 ||
		!configIdentifier.MatchString(position[0]) || !ValidWorkItemID(position[1]) {
		return "", "", invalid("invalid_cursor", "待办分页标识无效")
	}
	return position[0], position[1], nil
}

func scanRows[T any](rows *sql.Rows, err error, scan func(scanner) (T, error)) ([]T, error) {
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scan)
}

func indexBy[T any](items []T, key func(T) string) map[string]T {
	return validate.IndexBy(items, key)
}

func validRecordIDs(ids []string, limit int) bool {
	if len(ids) > limit {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !ValidWorkItemID(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func validDefinitionIDs(ids []string, limit int) bool {
	return validate.ValidDefinitionIDs(ids, limit)
}

func configText(value string, max int) bool {
	return validate.StrictConfigText(value, max)
}

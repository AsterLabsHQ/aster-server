// Package workitem implements the workitem bounded context, owning
// record_comments, record_comment_mentions, record_comment_files,
// record_comment_reactions, record_development_links, record_followers,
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

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	filesbiz "github.com/AsterLabsHQ/aster-server/internal/biz/files"
	searchmodel "github.com/AsterLabsHQ/aster-server/internal/biz/search/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/filestore"
	agenttx "github.com/AsterLabsHQ/aster-server/internal/data/tx/agent"
	configmodeltx "github.com/AsterLabsHQ/aster-server/internal/data/tx/configmodel"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	definitiontx "github.com/AsterLabsHQ/aster-server/internal/data/tx/definition"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
	reviewtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/review"
	searchtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/search"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

type (
	Member                         = workitemmodel.Member
	RecordCommentMentionEventData  = workitemmodel.RecordCommentMentionEventData
	ProjectEventResource           = workitemmodel.ProjectEventResource
	ProjectEventWriter             = workitemtx.ProjectEventWriter
	ProjectEventWriterFunc         = workitemtx.ProjectEventWriterFunc
	CreateRecordInitialLink        = workitemmodel.CreateRecordInitialLink
	RecordFormWorkflow             = workitemmodel.RecordFormWorkflow
	RecordLinkViewColumn           = workitemmodel.RecordLinkViewColumn
	RecordLinkViewField            = workitemmodel.RecordLinkViewField
	RecordLinkCandidate            = workitemmodel.RecordLinkCandidate
	RelatedViewAttachPreviewItem   = workitemmodel.RelatedViewAttachPreviewItem
	RelatedViewFieldAdjustment     = workitemmodel.RelatedViewFieldAdjustment
	RecordQueryFilter              = workitemmodel.RecordQueryFilter
	RecordRelatedViewOperations    = workitemmodel.RecordRelatedViewOperations
	RecordRelatedViewSettings      = workitemmodel.RecordRelatedViewSettings
	RecordRelatedViewColumn        = workitemmodel.RecordRelatedViewColumn
	RecordRelatedViewItem          = workitemmodel.RecordRelatedViewItem
	RecordTreeQuery                = workitemmodel.RecordTreeQuery
	RecordTreePage                 = workitemmodel.RecordTreePage
	RecordTreeRow                  = workitemmodel.RecordTreeRow
	WorkItemQuerySnapshot          = workitemmodel.WorkItemQuerySnapshot
	RecordValuesUpdateInput        = workitemtx.UpdateRecordTxInput
	DetailTreeQueryInput           = workitemmodel.DetailTreeQueryInput
	LinkCollaborators              = workitemtx.LinkCollaborators
	PlanningHooks                  = workitemtx.PlanningHooks
	Schedule                       = workitemmodel.Schedule
	RecordHierarchyParent          = workitemmodel.RecordHierarchyParent
	CreatedTaskTemplateApplication = workitemmodel.CreatedTaskTemplateApplication
	RecordSchemaType               = workitemmodel.RecordSchemaType
	RecordSchemaWorkflow           = workitemmodel.RecordSchemaWorkflow
	RecordBusinessLineCreateForm   = workitemmodel.RecordBusinessLineCreateForm
	RecordFormField                = workitemmodel.RecordFormField
	RecordFormCrossSpaceField      = workitemmodel.RecordFormCrossSpaceField
	RecordRoleAppearanceOption     = workitemmodel.RecordRoleAppearanceOption
	RecordDetailLayout             = workitemmodel.RecordDetailLayout
	RecordDetailTab                = workitemmodel.RecordDetailTab
	RecordDetailRelatedView        = workitemmodel.RecordDetailRelatedView
	RecordDetailRelatedViewSource  = workitemmodel.RecordDetailRelatedViewSource
	RecordDetailRelatedViewColumn  = workitemmodel.RecordDetailRelatedViewColumn
	RecordRollupItem               = workitemmodel.RecordRollupItem
	RecordHistoryChange            = workitemmodel.RecordHistoryChange
	RecordHistoryActor             = workitemmodel.RecordHistoryActor
	scanner                        = platformdb.RowScanner
)

// Option configures optional dependencies on a workitem Service.
type Option func(*Service)

// WithSearchWriter supplies the index writer for comment mutations.
func WithSearchWriter(writer searchtx.Writer) Option {
	return func(s *Service) { s.searchWriter = writer }
}

// WithProjectEvents connects project-scoped audit, outbox, and follower/mention
// notification side effects inside the caller's write transaction.
func WithProjectEvents(writer workitemtx.ProjectEventWriter) Option {
	return func(s *Service) { s.projectEvents = writer }
}

// WithLinkCollaborators connects narrow transaction-bound hooks for unextracted
// plan deliverable publication checks and detail-tree queries.
func WithLinkCollaborators(collaborators workitemtx.LinkCollaborators) Option {
	return func(s *Service) { s.linkCollaborators = collaborators }
}

// WithRecordFlowWriter supplies the writer for pinned project flow revisions.
func WithRecordFlowWriter(writer definitiontx.ProjectRecordFlowWriter) Option {
	return func(s *Service) { s.recordFlowWriter = writer }
}

// WithReviewWriter supplies review issue gate checks.
func WithReviewWriter(writer reviewtx.Writer) Option {
	return func(s *Service) { s.reviewWriter = writer }
}

// WithCrossSpaceHooks supplies the cross-space writer for initial links.
func WithCrossSpaceHooks(hooks crossspacetx.Hooks) Option {
	return func(s *Service) { s.crossSpaceHooks = hooks }
}

// WithPlanningHooks connects the 5 narrow cross-domain write hooks pointing to
// unextracted planning (tasks, pending cross-project date rules, node preset
// dependencies, deleted-record plan cleanup, and plan deliverables/schedules).
func WithPlanningHooks(hooks workitemtx.PlanningHooks) Option {
	return func(s *Service) { s.planningHooks = hooks }
}

func WithHandoverReader(reader workitemtx.HandoverReader) Option {
	return func(s *Service) { s.handoverReader = reader }
}

// WithNotificationIntentReader connects member notification action-token
// verification to the read-only notification checks in the transaction.
func WithNotificationIntentReader(reader workitemtx.NotificationIntentReader) Option {
	return func(s *Service) { s.notificationIntent = reader }
}

// WithNotificationWriter connects in-transaction work-item notifications
// (such as notifying submitters when a pending cosign confirmation is invalidated).
func WithNotificationWriter(writer notificationtx.Writer) Option {
	return func(s *Service) { s.notifications = writer }
}

// WithFileLimits supplies the deployment's upload and project limits.
func WithFileLimits(limits filesbiz.Limits) Option {
	return func(s *Service) { s.fileLimits = limits }
}

// WithFileStore connects attachment metadata to its external object store.
func WithFileStore(store filestore.Store) Option {
	return func(s *Service) { s.files = store }
}

// WithAgentRuns admits the commands of running agents.
func WithAgentRuns(gate agenttx.RunGate) Option {
	return func(s *Service) { s.agentRuns = gate }
}

// Service owns work-item core writes, lifecycle/recycle bin, batch commands,
// node flow execution & intents, workflow migration, collaboration (comments,
// @-mentions, followers), project attachments, project role default bindings,
// record links, and local related views.
type Service struct {
	recordWrites       RecordWriteCollaborators
	recordCreation     *workitembiz.CreationUsecase
	tx                 *platformdb.TxManager
	searchWriter       searchtx.Writer
	recordFlowWriter   definitiontx.ProjectRecordFlowWriter
	reviewWriter       reviewtx.Writer
	crossSpaceHooks    crossspacetx.Hooks
	projectEvents      workitemtx.ProjectEventWriter
	linkCollaborators  workitemtx.LinkCollaborators
	planningHooks      workitemtx.PlanningHooks
	notificationIntent workitemtx.NotificationIntentReader
	handoverReader     workitemtx.HandoverReader
	notifications      notificationtx.Writer
	files              filestore.Store
	fileLimits         filesbiz.Limits
	agentRuns          agenttx.RunGate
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
// use by other contexts in the same transaction.
func Writer(writes RecordWriteCollaborators) workitemtx.Writer {
	return workitemtx.Writer{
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
func (s *Service) Writer() workitemtx.Writer {
	w := Writer(s.recordWrites)
	w.RecordPipeline = s.Pipeline()
	return w
}

// Pipeline returns the RecordPipeline backed directly by this Service.
func (s *Service) Pipeline() workitemtx.RecordPipeline {
	return recordPipelineAdapter{service: s}
}

// ProjectRoleDefaultCollaborator returns the definition publication collaborator
// that validates and prunes work-item project role default bindings.
func ProjectRoleDefaultCollaborator() configmodeltx.ProjectRoleDefaultCollaborator {
	return roleDefaultBindingsWriter{}
}

func (s *Service) appendProjectEvent(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, eventType string, resource ProjectEventResource, data any) error {
	return s.appendProjectEventWithChanges(ctx, tx, actor, projectID, eventType, resource, data, nil, nil)
}

func (s *Service) appendProjectEventWithChanges(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, eventType string,
	resource ProjectEventResource, data any, changes []RecordHistoryChange, syncAudit workitemtx.CrossSpaceEventAudit,
) error {
	if s.projectEvents == nil {
		return nil
	}
	if extended, ok := s.projectEvents.(workitemtx.ProjectEventWriterWithChanges); ok {
		return extended.AppendProjectEventWithChanges(ctx, tx, actor, projectID, eventType, resource, data, changes, syncAudit)
	}
	return s.projectEvents.AppendProjectEvent(ctx, tx, actor, projectID, eventType, resource, data)
}

func recordResource(record workitembiz.Record) ProjectEventResource {
	return ProjectEventResource{Type: "work_item", ID: record.ID, Revision: record.Revision}
}

func (s *Service) searchDocuments(ctx context.Context) searchtx.Writer {
	if s.searchWriter != nil {
		return s.searchWriter
	}
	return searchtx.WriterFrom(ctx)
}

func (s *Service) syncRecordSearchText(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record workitembiz.Record, titleChanged bool, fieldIDs []string) error {
	writer := s.searchDocuments(ctx)
	if writer == nil || (!titleChanged && len(fieldIDs) == 0) {
		return nil
	}
	return writer.SyncRecordTexts(ctx, tx, tenantID, projectID, searchmodel.RecordTextInput{
		ID: record.ID, TypeID: record.TypeID, Title: record.Title, Values: record.Values,
		TitleChanged: titleChanged, FieldIDs: fieldIDs,
	})
}

func (s *Service) removeRecordSearchDocuments(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordIDs []string) error {
	writer := s.searchDocuments(ctx)
	if writer == nil {
		return nil
	}
	return writer.RemoveRecordDocuments(ctx, tx, tenantID, projectID, recordIDs)
}

func (s *Service) syncRecordSearchDocumentsBatch(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordIDs []string) error {
	writer := s.searchDocuments(ctx)
	if writer == nil {
		return nil
	}
	return writer.SyncRecordDocumentsBatch(ctx, tx, tenantID, projectID, recordIDs)
}

func (s *Service) pinRecordFlowTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64, typeID, flowKey string, snapshot []byte) error {
	writer := s.recordFlowWriter
	if writer == nil {
		writer = definitiontx.ProjectRecordFlowWriterFrom(ctx)
	}
	if writer == nil {
		return errs.Invalid("missing_record_flow_writer", "workitem record flow writer is not configured")
	}
	return writer.PinRecordFlow(ctx, tx, tenantID, projectID, configRevision, typeID, flowKey, snapshot)
}

func (s *Service) crossSpaceHooksFor(ctx context.Context) crossspacetx.Hooks {
	if hooks := crossspacetx.HooksFrom(ctx); hooks.Writer.WriteInitialLinks != nil || hooks.OnProjectEvent != nil {
		return hooks
	}
	return s.crossSpaceHooks
}

func (s *Service) reviewWriterFor(ctx context.Context) reviewtx.Writer {
	if w := reviewtx.WriterFrom(ctx); w.ClosedIssueSources != nil || w.HasOpenReviewIssues != nil || w.MoveReviewIssueGates != nil {
		return w
	}
	return s.reviewWriter
}

func (s *Service) appendLinkEvent(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, eventType string, link workitembiz.Link) error {
	resource := ProjectEventResource{
		Type: "record_link",
		ID:   eventmodel.RecordLinkResourceID(actor.TenantID(), projectID, link.RelationID, link.SourceID, link.TargetID),
	}
	return s.appendProjectEvent(ctx, tx, actor, projectID, eventType, resource, link)
}

func (s *Service) requireDeliverableLinkPublication(ctx context.Context, access recordAccess, revision int64, link workitembiz.Link) error {
	if access.admin || s.linkCollaborators.RequireDeliverableLinkPublication == nil {
		return nil
	}
	return s.linkCollaborators.RequireDeliverableLinkPublication(ctx, access.tx, access.actor, access.projectID, access.admin, revision, link)
}

func (s *Service) writeProject(ctx context.Context, actor workitembiz.Actor, projectID, applicationScope string, fn func(*sql.Tx, int64) error) error {
	return s.writeProjectWithTenantGuard(ctx, actor, projectID, applicationScope, false, fn)
}

func (s *Service) syncRecordCommentSearchDocument(ctx context.Context, tx *sql.Tx, tenantID, projectID string, comment workitembiz.RecordComment) error {
	if s.searchWriter == nil {
		return nil
	}
	names := make([]string, len(comment.Files))
	for i, file := range comment.Files {
		names[i] = file.Name
	}
	return s.searchWriter.SyncRecordComment(ctx, tx, tenantID, projectID, searchmodel.RecordCommentInput{
		RecordID:  comment.RecordID,
		CommentID: comment.ID,
		Body:      comment.Body,
		FileNames: names,
	})
}

func (s *Service) removeRecordCommentSearchDocument(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, commentID string) error {
	if s.searchWriter == nil {
		return nil
	}
	return s.searchWriter.SyncRecordComment(ctx, tx, tenantID, projectID, searchmodel.RecordCommentInput{
		RecordID:  recordID,
		CommentID: commentID,
		Body:      "",
	})
}

func invalid(code, message string) error { return errs.Invalid(code, message) }

func missing(code, message string) error { return errs.NotFound(code, message) }

func conflict(code, message string) error { return errs.Conflict(code, message) }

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
	return workitemmodel.RecordPageLimit(limit)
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
		!workitembiz.ConfigIdentifier.MatchString(position.ID) {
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
		!workitembiz.ConfigIdentifier.MatchString(position[0]) || !workitembiz.ValidWorkItemID(position[1]) {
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
		if !workitembiz.ValidWorkItemID(id) || seen[id] {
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

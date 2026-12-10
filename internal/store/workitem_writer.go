package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/workitemkit"
)

var (
	errMissingWorkItemIdempotencyWriter = errors.New("workitem idempotency receipt writer is required")
	errMissingWorkItemRecordNodeReader  = errors.New("workitem record node reader is required")
	errMissingWorkItemRecordPipeline    = errors.New("workitem record pipeline is required")
	defaultTestWorkItemWriter           workitemkit.Writer
	defaultTestWorkItemPipelineFactory  func(*Store) workitemkit.RecordPipeline
)

// WithWorkItemWriter injects transaction-bound workitem write contracts owned
// by the workitem domain into legacy Store write transactions.
func WithWorkItemWriter(writer workitemkit.Writer) StoreOption {
	return func(s *Store) { s.workItemWriter = writer }
}

// BindWorkItemPipeline attaches the domain/workitem transactional RecordPipeline
// to this Store so unextracted planning, review collaborators, and Phase-2 node
// paths call forward into internal/domain/workitem.
func (s *Store) BindWorkItemPipeline(pipeline workitemkit.RecordPipeline) {
	if s != nil && pipeline != nil {
		s.workItemWriter.RecordPipeline = pipeline
	}
}

// CrossSpaceHooks returns the cross-space hooks configured on this Store.
func (s *Store) CrossSpaceHooks() crossspacekit.Hooks {
	if s == nil {
		return crossspacekit.Hooks{}
	}
	return s.crossSpaceHooks
}

func mergeWorkItemWriter(dst *workitemkit.Writer, src workitemkit.Writer) {
	if src.AttachmentClaims != nil {
		dst.AttachmentClaims = src.AttachmentClaims
	}
	if src.RoleDefaultBindings != nil {
		dst.RoleDefaultBindings = src.RoleDefaultBindings
	}
	if src.Links != nil {
		dst.Links = src.Links
	}
	if src.RecordCommands != nil {
		dst.RecordCommands = src.RecordCommands
	}
	if src.RecordLifecycle != nil {
		dst.RecordLifecycle = src.RecordLifecycle
	}
	if src.RecordNumbering != nil {
		dst.RecordNumbering = src.RecordNumbering
	}
	if src.IdempotencyReceipts != nil {
		dst.IdempotencyReceipts = src.IdempotencyReceipts
	}
	if src.RecordAssignments != nil {
		dst.RecordAssignments = src.RecordAssignments
	}
	if src.RecordNodes != nil {
		dst.RecordNodes = src.RecordNodes
	}
	if src.RecordNodeReads != nil {
		dst.RecordNodeReads = src.RecordNodeReads
	}
	if src.RecordNodeIntents != nil {
		dst.RecordNodeIntents = src.RecordNodeIntents
	}
	if src.RecordWorkflowMigrations != nil {
		dst.RecordWorkflowMigrations = src.RecordWorkflowMigrations
	}
	if src.RecordPipeline != nil {
		dst.RecordPipeline = src.RecordPipeline
	}
}

func (s *Store) withWorkItemWriter(ctx context.Context) context.Context {
	writer := defaultTestWorkItemWriter
	mergeWorkItemWriter(&writer, workitemkit.WriterFrom(ctx))
	if s != nil {
		mergeWorkItemWriter(&writer, s.workItemWriter)
		if writer.RecordPipeline == nil && defaultTestWorkItemPipelineFactory != nil {
			writer.RecordPipeline = defaultTestWorkItemPipelineFactory(s)
		}
	}
	return workitemkit.WithWriter(ctx, writer)
}

// workItemWriterFrom resolves one workitem write contract from the ctx writer,
// then the test default, and reports missing explicitly.
func workItemWriterFrom[T comparable](ctx context.Context, pick func(workitemkit.Writer) T, missing error) (T, error) {
	var zero T
	writer := pick(workitemkit.WriterFrom(ctx))
	if writer == zero {
		writer = pick(defaultTestWorkItemWriter)
	}
	if writer == zero {
		return zero, missing
	}
	return writer, nil
}

func idempotencyReceiptWriterFrom(ctx context.Context) (workitemkit.IdempotencyReceiptWriter, error) {
	return workItemWriterFrom(ctx, func(w workitemkit.Writer) workitemkit.IdempotencyReceiptWriter { return w.IdempotencyReceipts }, errMissingWorkItemIdempotencyWriter)
}

func recordNodeReaderFrom(ctx context.Context) (workitemkit.RecordNodeReader, error) {
	return workItemWriterFrom(ctx, func(w workitemkit.Writer) workitemkit.RecordNodeReader { return w.RecordNodeReads }, errMissingWorkItemRecordNodeReader)
}

func recordPipelineFrom(ctx context.Context) (workitemkit.RecordPipeline, error) {
	pipeline := workitemkit.WriterFrom(ctx).RecordPipeline
	if pipeline == nil {
		pipeline = defaultTestWorkItemWriter.RecordPipeline
	}
	if pipeline == nil {
		return nil, errMissingWorkItemRecordPipeline
	}
	return pipeline, nil
}

func workItemActorFromPrincipal(principal Principal) (workitemkit.Actor, error) {
	if principal.MemberID == "" && principal.InstallationID == "" && principal.AppID == "" && principal.TenantID != "" {
		return workitemkit.Actor{SystemTenantID: principal.TenantID, RequestID: principal.RequestID}, nil
	}
	subject, err := principal.AuthorizationSubject()
	if err != nil {
		return workitemkit.Actor{}, err
	}
	actor := workitemkit.Actor{Subject: subject, RequestID: principal.RequestID}
	if principal.IsApplication() {
		if bearer, err := principal.InstallationBearer(); err == nil {
			actor.Bearer = bearer
		}
	}
	return actor, nil
}

func workItemAccessFromRecordAccess(access recordAccess) (workitemkit.AccessContext, error) {
	actor, err := workItemActorFromPrincipal(access.actor)
	if err != nil {
		return workitemkit.AccessContext{}, err
	}
	return workitemkit.AccessContext{
		Actor:         actor,
		ProjectID:     access.projectID,
		Admin:         access.admin,
		ProjectEditor: access.projectEditor,
		Writing:       access.writing,
	}, nil
}

func principalFromWorkItemActor(actor workitemkit.Actor) (Principal, error) {
	if actor.IsSystem() {
		return Principal{TenantID: actor.SystemTenantID, RequestID: actor.RequestID}, nil
	}
	principal := Principal{TenantID: actor.TenantID(), MemberID: actor.MemberID(), RequestID: actor.RequestID}
	if actor.Kind() == authz.Installation {
		if actor.Bearer != (authz.InstallationBearer{}) {
			var err error
			principal, err = PrincipalFromInstallationBearer(actor.Bearer)
			if err != nil {
				return Principal{}, invalidApplicationToken()
			}
			principal.RequestID = actor.RequestID
		} else {
			principal.AppID = actor.Subject.ApplicationID()
			principal.InstallationID = actor.Subject.InstallationID()
		}
	}
	return principal, nil
}

func roleChangeEventPayload(data any) (roleIDs []string, previous map[string][]string, hasPrevious bool) {
	switch fields := data.(type) {
	case workitemkit.RecordRolesChangedEventData:
		if fields.Before != nil {
			return fields.RoleIDs, fields.Before.RoleAssignments, true
		}
		return fields.RoleIDs, nil, false
	case map[string][]string:
		return fields["roleIds"], nil, false
	case map[string]any:
		if ids, ok := fields["roleIds"].([]string); ok {
			return ids, nil, false
		}
	}
	return nil, nil, false
}

// AppendWorkItemProjectEventTx appends a project-scoped audit and outbox event
// (plus follower / mention notification fan-out) inside the caller's write
// transaction until eventkit owns project events.
func AppendWorkItemProjectEventTx(ctx context.Context, tx *sql.Tx, repo *Store, actor Principal, projectID, eventType, resourceType, resourceID string, revision int64, data any) error {
	return AppendWorkItemProjectEventWithChangesTx(ctx, tx, repo, actor, projectID, eventType, resourceType, resourceID, revision, data, nil, nil)
}

// AppendWorkItemProjectEventWithChangesTx appends a project-scoped audit and
// outbox event with structured field history changes and optional cross-space
// sync audit attribution.
func AppendWorkItemProjectEventWithChangesTx(ctx context.Context, tx *sql.Tx, repo *Store, actor Principal, projectID, eventType, resourceType, resourceID string, revision int64, data any, changes []RecordHistoryChange, syncAudit workitemkit.CrossSpaceEventAudit) error {
	if repo != nil {
		ctx = repo.withNotificationWriter(ctx)
	}
	return appendProjectEventWithChanges(ctx, tx, actor, projectID, eventType, eventResource{Type: resourceType, ID: resourceID, Revision: revision}, data, changes, syncAudit)
}

func workItemRecordFrom(record Record) workitemkit.Record {
	out := workitemkit.Record{
		ID:                      record.ID,
		Parent:                  record.Parent,
		ChildCount:              record.ChildCount,
		DisplayCode:             record.DisplayCode,
		TypeID:                  record.TypeID,
		BusinessLineID:          record.BusinessLineID,
		Title:                   record.Title,
		Status:                  record.Status,
		Values:                  record.Values,
		WorkItemRevision:        record.WorkItemRevision,
		Revision:                record.Revision,
		OwnerID:                 record.OwnerID,
		AssigneeIDs:             record.AssigneeIDs,
		PredecessorIDs:          record.PredecessorIDs,
		Workflow:                record.Workflow,
		Schedule:                (*workitemkit.Schedule)(record.Schedule),
		ArchivedAt:              record.ArchivedAt,
		WorkflowID:              record.WorkflowID,
		RoleAssignments:         record.RoleAssignments,
		FlowTransitions:         record.FlowTransitions,
		RoleDefinitions:         record.RoleDefinitions,
		HasNodeFlow:             record.HasNodeFlow,
		HasNewWorkflowVersion:   record.HasNewWorkflowVersion,
		TaskTemplateApplication: (*workitemkit.CreatedTaskTemplateApplication)(record.TaskTemplateApplication),
	}
	out.SetInactiveRoleIDs(record.inactiveRoleIDs)
	out.SetRecoveredRevision(record.recoveredRevision)
	return out
}

func storeRecordFromWorkItem(record workitemkit.Record) Record {
	return Record{
		ID:                      record.ID,
		Parent:                  record.Parent,
		ChildCount:              record.ChildCount,
		DisplayCode:             record.DisplayCode,
		TypeID:                  record.TypeID,
		BusinessLineID:          record.BusinessLineID,
		Title:                   record.Title,
		Status:                  record.Status,
		Values:                  record.Values,
		WorkItemRevision:        record.WorkItemRevision,
		Revision:                record.Revision,
		OwnerID:                 record.OwnerID,
		AssigneeIDs:             record.AssigneeIDs,
		PredecessorIDs:          record.PredecessorIDs,
		Workflow:                record.Workflow,
		Schedule:                (*Schedule)(record.Schedule),
		ArchivedAt:              record.ArchivedAt,
		WorkflowID:              record.WorkflowID,
		RoleAssignments:         record.RoleAssignments,
		FlowTransitions:         record.FlowTransitions,
		RoleDefinitions:         record.RoleDefinitions,
		HasNodeFlow:             record.HasNodeFlow,
		HasNewWorkflowVersion:   record.HasNewWorkflowVersion,
		TaskTemplateApplication: (*CreatedTaskTemplateApplication)(record.TaskTemplateApplication),
		inactiveRoleIDs:         record.InactiveRoleIDs(),
		recoveredRevision:       record.RecoveredRevision(),
	}
}

func workItemCreateInputFrom(input CreateRecordInput) workitemkit.CreateWorkItemInput {
	return workitemkit.CreateWorkItemInput{
		ExpectedConfigRevision:                  input.ExpectedConfigRevision,
		ExpectedWorkflowID:                      input.ExpectedWorkflowID,
		ExpectedRoleDefaultsRevision:            input.ExpectedRoleDefaultsRevision,
		ExpectedCrossSpaceFieldBindingsRevision: input.ExpectedCrossSpaceFieldBindingsRevision,
		ExpectedBusinessLineDirectoryRevision:   input.ExpectedBusinessLineDirectoryRevision,
		TypeID:                                  input.TypeID,
		BusinessLineID:                          input.BusinessLineID,
		SkipBusinessLineDefault:                 input.SkipBusinessLineDefault,
		Title:                                   input.Title,
		Values:                                  input.Values,
		OwnerID:                                 input.OwnerID,
		OwnerNodeID:                             input.OwnerNodeID,
		AssigneeIDs:                             input.AssigneeIDs,
		Schedule:                                (*workitemkit.Schedule)(input.Schedule),
		WorkflowID:                              input.WorkflowID,
		RoleAssignments:                         input.RoleAssignments,
		RoleAppearanceOverrides:                 input.RoleAppearanceOverrides,
		TaskTemplate:                            input.TaskTemplate,
		InitialLinks:                            input.InitialLinks,
		CrossSpaceFieldValues:                   input.CrossSpaceFieldValues,
		CrossSpaceRelatedView:                   input.CrossSpaceRelatedView,
	}
}

// WorkItemLinkCollaborators exposes the narrow read-only detail-tree query
// collaborator for workitem links.
func WorkItemLinkCollaborators(_ *Store) workitemkit.LinkCollaborators {
	return workitemkit.LinkCollaborators{
		QueryDetailTree: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, input workitemkit.DetailTreeQueryInput) (workitemkit.RecordTreePage, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return workitemkit.RecordTreePage{}, err
			}
			access, err := loadRecordAccess(ctx, tx, principal, input.ProjectID)
			if err != nil {
				return workitemkit.RecordTreePage{}, err
			}
			access.admin = input.Admin
			view := SavedView{ID: input.View.ID, ViewInput: relatedTreeViewInput(input.View, input.AnchorTypeID)}
			tree, _, err := projectTreeViewDefinition(&input.Config, view.ViewInput)
			if err != nil {
				return workitemkit.RecordTreePage{}, conflict("stale_related_tree_view", "详情树或其层级已更改，请重新打开详情")
			}
			digest := sha256.Sum256([]byte("record-related-tree:v1\x00" + input.FormID + "\x00" + string(input.AnchorRevision)))
			viewRevision := ProjectViewReadRevision(hex.EncodeToString(digest[:]))
			page, err := queryRecordTree(ctx, access, tree, view, input.ConfigRevision, viewRevision, input.AnchorID, RecordTreeQuery(input.Query))
			if err != nil {
				return workitemkit.RecordTreePage{}, err
			}
			rows := make([]workitemkit.RecordTreeRow, len(page.Rows))
			for i, row := range page.Rows {
				item := row.Record
				rows[i] = workitemkit.RecordTreeRow{
					Record: workitemkit.WorkItemQuerySnapshot{
						ID:                    item.ID,
						DisplayCode:           item.DisplayCode,
						TypeID:                item.TypeID,
						BusinessLineID:        item.BusinessLineID,
						Title:                 item.Title,
						Status:                item.Status,
						Values:                item.Values,
						AssigneeIDs:           item.AssigneeIDs,
						CreatedAt:             item.CreatedAt,
						CanEdit:               item.CanEdit,
						HasNewWorkflowVersion: item.HasNewWorkflowVersion,
						Revision:              item.WorkItemRevision,
					},
					ProjectID:   row.ProjectID,
					Level:       row.Level,
					ParentID:    row.ParentID,
					ChildCount:  row.ChildCount,
					HasChildren: row.HasChildren,
					Context:     row.Context,
					ChildCursor: row.ChildCursor,
				}
			}
			return workitemkit.RecordTreePage{
				Rows:           rows,
				NextCursor:     page.NextCursor,
				Truncated:      page.Truncated,
				ConfigRevision: page.ConfigRevision,
				ViewRevision:   string(page.ViewRevision),
			}, nil
		},
	}
}

// --- L2 workitemkit & crossspacekit type aliases and forward calls for remaining store paths ---

type (
	recordFlowSnapshot                = workitemkit.RecordFlowSnapshot
	recordNodeState                   = workitemkit.RecordNodeState
	recordNodeGraph                   = workitemkit.RecordNodeGraph
	RecordHistoryChange               = workitemkit.RecordHistoryChange
	CreateRecordTaskTemplateInput     = workitemkit.CreateRecordTaskTemplateInput
	TaskTemplateItemAssignments       = workitemkit.TaskTemplateItemAssignments
	RecordNodeActionInput             = workitemkit.RecordNodeActionInput
	RecordNodeRevision                = workitemkit.RecordNodeRevision
	WorkItemQuerySnapshot             = workitemkit.WorkItemQuerySnapshot
	RecordWorkflowMigrationNodeChange = workitemkit.RecordWorkflowMigrationNodeChange
	RelatedViewAttachTarget           = crossspacekit.RelatedViewAttachTarget
	fieldDateRange                    = workitemkit.FieldDateRange
	idempotencyReceiptScope           = workitemkit.IdempotencyReceiptScope
	storedIdempotencyReceipt          = workitemkit.StoredIdempotencyReceipt
)

const (
	nodeInactive                    = workitemkit.NodeInactive
	nodeWaiting                     = workitemkit.NodeWaiting
	nodeActive                      = workitemkit.NodeActive
	nodeCompleted                   = workitemkit.NodeCompleted
	nodeSkipped                     = workitemkit.NodeSkipped
	attachmentFieldKind             = workitemkit.AttachmentFieldKind
	maxRecordNodeAssignees          = workitemkit.MaxRecordNodeAssignees
	maxRecordAttachments            = workitemkit.MaxRecordAttachments
	maxProjectRoleDefaultBindings   = 200
	maxProjectRoleDefaultMembers    = 50
	businessLineNodeSuperAdmin      = workitemkit.BusinessLineNodeSuperAdmin
	recordNodeOverrideAction        = workitemkit.RecordNodeOverrideAction
	recordNodeAssigneesChangedEvent = workitemkit.RecordNodeAssigneesChangedEvent
	migratedNodeComplete            = workitemkit.MigratedNodeComplete
	workTimeEntryRecordMatch        = workitemkit.WorkTimeEntryRecordMatch
	recordHasNewWorkflowVersionSQL  = workitemkit.RecordHasNewWorkflowVersionSQL
	idempotencyReceiptExistsSQL     = workitemkit.IdempotencyReceiptExistsSQL
	memberProjectReceiptSQL         = workitemkit.MemberProjectReceiptSQL
	installationReceiptSQL          = workitemkit.InstallationReceiptSQL
)

func nodeActionTime() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

func storeWorkItemErr(err error) error {
	if err == nil {
		return nil
	}
	mapped := errs.MapHTTP(err)
	if !mapped.Internal && mapped.Code != "" {
		return &Error{Status: mapped.Status, Code: mapped.Code, Message: mapped.Message}
	}
	return err
}

func configuredProjectType(config ProjectDefinition, typeID string) (ProjectWorkItemType, error) {
	kind, err := workitemkit.ConfiguredProjectType(config, typeID)
	return kind, storeWorkItemErr(err)
}

func projectTypeFields(config ProjectDefinition, kind ProjectWorkItemType) map[string]Field {
	return workitemkit.ProjectTypeFields(config, kind)
}

func projectWorkflowRoleDefinitions(config ProjectDefinition, kind ProjectWorkItemType) []ProjectRoleDefinition {
	return workitemkit.ProjectWorkflowRoleDefinitions(config, kind)
}

func validateRecordFieldValue(field Field, value json.RawMessage) error {
	return storeWorkItemErr(workitemkit.ValidateRecordFieldValue(field, value))
}

func validateSnapshotFieldValue(field Field, value json.RawMessage) error {
	return storeWorkItemErr(workitemkit.ValidateSnapshotFieldValue(field, value))
}

func validateFieldValue(field Field, raw json.RawMessage) (string, error) {
	selected, err := workitemkit.ValidateFieldValue(field, raw)
	return selected, storeWorkItemErr(err)
}

func recordDefaults(values map[string]json.RawMessage, config ProjectDefinition, kind ProjectWorkItemType) (map[string]json.RawMessage, error) {
	res, err := workitemkit.RecordDefaults(values, config, kind)
	return res, storeWorkItemErr(err)
}

func recordDefaultsWithInputs(values map[string]json.RawMessage, config ProjectDefinition, kind ProjectWorkItemType, runtimeInputs []string) (map[string]json.RawMessage, error) {
	res, err := workitemkit.RecordDefaultsWithInputs(values, config, kind, runtimeInputs)
	return res, storeWorkItemErr(err)
}

func validFieldJSON(raw []byte) bool                { return workitemkit.ValidFieldJSON(raw) }
func validFieldJSONEscapes(raw []byte) bool         { return workitemkit.ValidFieldJSONEscapes(raw) }
func validFieldURL(value string) bool               { return workitemkit.ValidFieldURL(value) }
func validTagLabel(value string) bool               { return workitemkit.ValidTagLabel(value) }
func recordValueCleared(value json.RawMessage) bool { return workitemkit.RecordValueCleared(value) }
func isMemberField(kind string) bool                { return workitemkit.IsMemberField(kind) }
func parseFieldIDList(raw json.RawMessage) ([]string, error) {
	ids, err := workitemkit.ParseFieldIDList(raw)
	return ids, storeWorkItemErr(err)
}
func parseFieldDateRange(raw json.RawMessage) (fieldDateRange, error) {
	dr, err := workitemkit.ParseFieldDateRange(raw)
	return dr, storeWorkItemErr(err)
}
func choiceFieldOptions(field Field, value json.RawMessage) []string {
	return workitemkit.ChoiceFieldOptions(field, value)
}
func memberFieldValues(field Field, value json.RawMessage) []string {
	return workitemkit.MemberFieldValues(field, value)
}
func filterReleaseItems[T any](items []T, visible func(T) bool) []T {
	return workitemkit.FilterReleaseItems(items, visible)
}
func matchesGroupIDs(active, required []string) bool {
	return workitemkit.MatchesGroupIDs(active, required)
}
func compileRecordNodeGraph(flow ProjectNodeFlow) recordNodeGraph {
	return workitemkit.CompileRecordNodeGraph(flow)
}
func newRecordNodeState(flow ProjectNodeFlow) recordNodeState {
	return workitemkit.NewRecordNodeState(flow)
}
func nodeConditionMatches(condition ProjectNodeCondition, values map[string]json.RawMessage) bool {
	return workitemkit.NodeConditionMatches(condition, values)
}
func recordNodeAssigneesFromEditors(roles map[string][]string, node ProjectWorkflowNode, explicit, editors []string) map[string]bool {
	return workitemkit.RecordNodeAssigneesFromEditors(roles, node, explicit, editors)
}
func resolveNodeAssigneeDefaults(node ProjectWorkflowNode, record Record, businessLineKey string, bindings map[string][]string) ([]string, error) {
	res, err := workitemkit.ResolveNodeAssigneeDefaults(node, workItemRecordFrom(record), businessLineKey, bindings)
	return res, storeWorkItemErr(err)
}
func recordNodeAssigneePhaseEditable(node ProjectWorkflowNode, record Record, flow recordFlowSnapshot, phase string, managesRestricted bool) bool {
	return workitemkit.RecordNodeAssigneePhaseEditable(node, workItemRecordFrom(record), flow, phase, managesRestricted)
}
func containsNodeRole(roleIDs []string, roles map[string][]string, memberID string) bool {
	return workitemkit.ContainsNodeRole(roleIDs, roles, memberID)
}
func normalizeRecordRoles(input map[string][]string) (map[string][]string, error) {
	res, err := workitemkit.NormalizeRecordRoles(input)
	return res, storeWorkItemErr(err)
}
func effectiveInactiveRecordRoleIDs(kind ProjectWorkItemType, overrides map[string]bool, businessLineKey string, values map[string]json.RawMessage) ([]string, error) {
	res, err := workitemkit.EffectiveInactiveRecordRoleIDs(kind, overrides, businessLineKey, values)
	return res, storeWorkItemErr(err)
}
func validateInactiveRoleAssignments(assignments map[string][]string, inactive []string) error {
	return storeWorkItemErr(workitemkit.ValidateInactiveRoleAssignments(assignments, inactive))
}
func applyRecordRoleDefaultsFromBindings(kind ProjectWorkItemType, explicit map[string][]string, record *Record, bindings map[string][]string, businessLineKey string, ancestorRoutingKeys ...string) error {
	rec := workItemRecordFrom(*record)
	if err := workitemkit.ApplyRecordRoleDefaultsFromBindings(kind, explicit, &rec, bindings, businessLineKey, ancestorRoutingKeys...); err != nil {
		return storeWorkItemErr(err)
	}
	record.RoleAssignments = rec.RoleAssignments
	return nil
}

func buildRecordFlow(config ProjectDefinition, kind ProjectWorkItemType, workflowID string, fallback *Workflow) (recordFlowSnapshot, error) {
	res, err := workitemkit.BuildRecordFlow(config, kind, workflowID, fallback)
	return res, storeWorkItemErr(err)
}
func applyRecordFlowSnapshot(flow recordFlowSnapshot, record *Record, workflowID string) {
	rec := workItemRecordFrom(*record)
	flow.Apply(&rec, workflowID)
	*record = storeRecordFromWorkItem(rec)
}
func withoutNodeDeliverableGeneration(flow *ProjectNodeFlow) *ProjectNodeFlow {
	return workitemkit.WithoutNodeDeliverableGeneration(flow)
}
func withoutPlanDeliverableGeneration(plan *ProjectPlanDeliverables) *ProjectPlanDeliverables {
	return workitemkit.WithoutPlanDeliverableGeneration(plan)
}
func authorizeRecordTransition(actor Principal, record Record, status string) (*RecordTransitionForm, error) {
	res, err := workitemkit.AuthorizeRecordTransition(actor.MemberID, workItemRecordFrom(record), status)
	return res, storeWorkItemErr(err)
}
func recordTransitionBranchValues(values map[string]json.RawMessage, submissionOnly []RecordHistoryChange) map[string]json.RawMessage {
	return workitemkit.RecordTransitionBranchValues(values, submissionOnly)
}
func applyRecordTransitionForm(values map[string]json.RawMessage, currentFields map[string]Field, input map[string]json.RawMessage, form *RecordTransitionForm, members map[string]struct{}) ([]RecordHistoryChange, error) {
	return workitemkit.ApplyRecordTransitionForm(values, currentFields, input, form, members)
}
func projectRecordNodeFlow(record Record, flow recordFlowSnapshot, state recordNodeState) RecordNodeFlow {
	return workitemkit.ProjectRecordNodeFlow(workItemRecordFrom(record), flow, state)
}

func recordHasNewWorkflowVersionAtSQL(projectSource, definitionRevision string) string {
	return workitemkit.RecordHasNewWorkflowVersionAtSQL(projectSource, definitionRevision)
}
func relatedViewSourceWorkflowSQL(ids []string, recordAlias string, bind func(any) string) string {
	if len(ids) == 0 {
		return ""
	}
	return " AND " + recordAlias + ".flow_key = ANY(" + bind(ids) + "::text[])"
}
func safeRecordCSVText(value string) string { return workitemkit.SafeRecordCSVText(value) }
func recordNodeOwnerRequired(node ProjectWorkflowNode) error {
	return workitemkit.RecordNodeOwnerRequired(node)
}
func recordNodeRoleUnassigned() error { return workitemkit.RecordNodeRoleUnassigned() }
func normalizeRecordNodeAction(input RecordNodeActionInput) RecordNodeActionInput {
	return workitemkit.NormalizeRecordNodeAction(input)
}
func validateRecordNodeActionBody(input RecordNodeActionInput) error {
	return workitemkit.ValidateRecordNodeActionBody(input)
}
func recordNodeWorkTimeRequired() error { return workitemkit.RecordNodeWorkTimeRequired() }
func checkRecordNodeConfirmation(attempt RecordNodeAttempt, node ProjectWorkflowNode, memberID string, eligible map[string]bool,
	input RecordNodeActionInput, overriding bool, now time.Time, evidence workitemkit.RecordNodeConclusionEvidence,
) (bool, bool, *RecordNodeConclusion, error) {
	return workitemkit.CheckRecordNodeConfirmation(attempt, node, memberID, eligible, input, overriding, now, evidence)
}
func finishRecordNodeAttempt(attempt *RecordNodeAttempt, outgoing []ProjectNodeEdge, values map[string]json.RawMessage, now time.Time) {
	workitemkit.FinishRecordNodeAttempt(attempt, outgoing, values, now)
}
func confirmRecordNodeAttempt(attempt *RecordNodeAttempt, memberID string, alreadyConfirmed, complete bool, input RecordNodeActionInput,
	conclusion *RecordNodeConclusion, outgoing []ProjectNodeEdge, values map[string]json.RawMessage, now time.Time,
) {
	workitemkit.ConfirmRecordNodeAttempt(attempt, memberID, alreadyConfirmed, complete, input, conclusion, outgoing, values, now)
}
func newIdempotencyReceiptScope(actor Principal, projectID, operation, key string) idempotencyReceiptScope {
	wiActor, _ := workItemActorFromPrincipal(actor)
	return workitemkit.NewIdempotencyReceiptScope(wiActor, projectID, operation, key)
}

func recordNodeFlow(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (*recordFlowSnapshot, error) {
	reader, err := recordNodeReaderFrom(ctx)
	if err != nil {
		return nil, err
	}
	return reader.RecordNodeFlowTx(ctx, tx, tenantID, projectID, recordID)
}

func loadRequiredRecordNodeFlow(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (recordFlowSnapshot, recordNodeState, error) {
	reader, err := recordNodeReaderFrom(ctx)
	if err != nil {
		return recordFlowSnapshot{}, recordNodeState{}, err
	}
	return reader.LoadRequiredRecordNodeFlowTx(ctx, tx, tenantID, projectID, recordID)
}

func loadRecordNodeState(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, nodes []ProjectWorkflowNode) (recordNodeState, error) {
	reader, err := recordNodeReaderFrom(ctx)
	if err != nil {
		return recordNodeState{}, err
	}
	return reader.LoadRecordNodeStateTx(ctx, tx, tenantID, projectID, recordID, nodes)
}

func loadActiveRecordNodeAttempts(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (recordNodeState, error) {
	reader, err := recordNodeReaderFrom(ctx)
	if err != nil {
		return recordNodeState{}, err
	}
	return reader.LoadActiveRecordNodeAttemptsTx(ctx, tx, tenantID, projectID, recordID)
}

func loadRecordNodeAssigneeSets(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (map[string][]string, error) {
	reader, err := recordNodeReaderFrom(ctx)
	if err != nil {
		return nil, err
	}
	return reader.LoadRecordNodeAssigneeSetsTx(ctx, tx, tenantID, projectID, recordID)
}

func recordNodeProjectEditors(ctx context.Context, tx *sql.Tx, tenantID, projectID string, memberIDs []string) ([]string, error) {
	reader, err := recordNodeReaderFrom(ctx)
	if err != nil {
		return nil, err
	}
	return reader.RecordNodeProjectEditorsTx(ctx, tx, tenantID, projectID, memberIDs)
}

func recordNodeAssignableEditors(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, memberIDs []string) ([]string, error) {
	reader, err := recordNodeReaderFrom(ctx)
	if err != nil {
		return nil, err
	}
	return reader.RecordNodeAssignableEditorsTx(ctx, tx, tenantID, projectID, recordID, memberIDs)
}

func resolveRecordNodeAssignees(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, roles map[string][]string, node ProjectWorkflowNode, explicit []string) (map[string]bool, bool, error) {
	reader, err := recordNodeReaderFrom(ctx)
	if err != nil {
		return nil, false, err
	}
	return reader.ResolveRecordNodeAssigneesTx(ctx, tx, tenantID, projectID, recordID, roles, node, explicit)
}

func loadProjectRoleDefaultBindings(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (workitemkit.ProjectRoleDefaultBindings, error) {
	reader, err := recordNodeReaderFrom(ctx)
	if err != nil {
		return workitemkit.ProjectRoleDefaultBindings{}, err
	}
	return reader.LoadProjectRoleDefaultBindingsTx(ctx, tx, tenantID, projectID)
}

func readHistoricalRecordBusinessLineRoutingKey(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (string, error) {
	reader, err := recordNodeReaderFrom(ctx)
	if err != nil {
		return "", err
	}
	return reader.ReadHistoricalRecordBusinessLineRoutingKeyTx(ctx, tx, tenantID, projectID, recordID)
}

func resolveBusinessLineNodeGrant(ctx context.Context, access recordAccess, record Record) (string, error) {
	reader, err := recordNodeReaderFrom(ctx)
	if err != nil {
		return "", err
	}
	accessCtx, err := workItemAccessFromRecordAccess(access)
	if err != nil {
		return "", err
	}
	return reader.ResolveBusinessLineNodeGrantTx(ctx, access.tx, accessCtx, workItemRecordFrom(record))
}

func canManageRestrictedRecordNode(ctx context.Context, access recordAccess, record Record) (bool, error) {
	if access.admin {
		return true, nil
	}
	role, err := resolveBusinessLineNodeGrant(ctx, access, record)
	return role == businessLineNodeSuperAdmin, err
}

func lookupIdempotencyReceipt(ctx context.Context, tx *sql.Tx, scope idempotencyReceiptScope) (*storedIdempotencyReceipt, error) {
	writer, err := idempotencyReceiptWriterFrom(ctx)
	if err != nil {
		return nil, err
	}
	return writer.LookupIdempotencyReceiptTx(ctx, tx, scope)
}

func saveIdempotencyReceipt(ctx context.Context, tx *sql.Tx, scope idempotencyReceiptScope, hash [sha256.Size]byte, response any) error {
	writer, err := idempotencyReceiptWriterFrom(ctx)
	if err != nil {
		return err
	}
	return writer.SaveIdempotencyReceiptTx(ctx, tx, workitemkit.IdempotencyReceipt{
		TenantID:       scope.TenantID,
		ProjectID:      scope.ProjectID,
		MemberID:       scope.MemberID,
		InstallationID: scope.InstallationID,
		Operation:      scope.Operation,
		Key:            scope.Key,
		RecordID:       scope.RecordID,
		RequestHash:    hash,
		Response:       response,
	})
}

func projectNodeFlowForAccess(ctx context.Context, access recordAccess, record Record, flow recordFlowSnapshot, state recordNodeState) (RecordNodeFlow, error) {
	pipeline, err := recordPipelineFrom(ctx)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	accessCtx, err := workItemAccessFromRecordAccess(access)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	return pipeline.ProjectNodeFlowForAccessTx(ctx, access.tx, accessCtx, workItemRecordFrom(record), flow, state)
}

func projectRecordNodeAssignees(ctx context.Context, access recordAccess, record Record, flow recordFlowSnapshot, result *RecordNodeFlow) error {
	pipeline, err := recordPipelineFrom(ctx)
	if err != nil {
		return err
	}
	accessCtx, err := workItemAccessFromRecordAccess(access)
	if err != nil {
		return err
	}
	return pipeline.ProjectRecordNodeAssigneesTx(ctx, access.tx, accessCtx, workItemRecordFrom(record), flow, result)
}

package planning

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"ones.local/backend/internal/contracts/automationcontract"
	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/kernel/authzread"
	"ones.local/backend/internal/kernel/configmodel"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/validate"
)

// Type aliases re-export the shared L2 planningkit contracts on domain/planning.
type (
	Actor                                           = planningcontract.Actor
	CrossProjectPlanEndpoint                        = planningcontract.CrossProjectPlanEndpoint
	CrossProjectPlanReference                       = planningcontract.CrossProjectPlanReference
	ProjectCrossProjectDateRuleSlot                 = planningcontract.ProjectCrossProjectDateRuleSlot
	CrossProjectDateRuleBinding                     = planningcontract.CrossProjectDateRuleBinding
	ProjectCrossProjectDateRuleBinding              = planningcontract.ProjectCrossProjectDateRuleBinding
	ProjectCrossProjectDateRuleBindings             = planningcontract.ProjectCrossProjectDateRuleBindings
	ReplaceProjectCrossProjectDateRuleBindingsInput = planningcontract.ReplaceProjectCrossProjectDateRuleBindingsInput
	DateRuleBindingVersion                          = planningcontract.DateRuleBindingVersion
	WorkItemRevision                                = planningcontract.WorkItemRevision
	NodePersonalPlanRevision                        = planningcontract.NodePersonalPlanRevision
	Schedule                                        = planningcontract.Schedule
	RecordNodeDynamicPlan                           = planningcontract.RecordNodeDynamicPlan
	RecordNodePersonalPlan                          = planningcontract.RecordNodePersonalPlan
	UpdateRecordNodePersonalPlanInput               = planningcontract.UpdateRecordNodePersonalPlanInput
	ProjectEventWriter                              = planningcontract.ProjectEventWriter
	ProjectEventWriterFunc                          = planningcontract.ProjectEventWriterFunc
	DateRuleBindingsWriter                          = planningcontract.DateRuleBindingsWriter
	DateRuleBindingsCollaborators                   = planningcontract.DateRuleBindingsCollaborators
	PersonalPlanContext                             = planningcontract.PersonalPlanContext
	PersonalPlanCollaborators                       = planningcontract.PersonalPlanCollaborators
	PlanSettingsRevision                            = planningcontract.PlanSettingsRevision
	PlanActivityRevision                            = planningcontract.PlanActivityRevision
	RecordTaskNodeBindingRevision                   = planningcontract.RecordTaskNodeBindingRevision
	PendingDateRuleRevision                         = planningcontract.PendingDateRuleRevision
	RecordPlanPendingDateRuleProof                  = planningcontract.RecordPlanPendingDateRuleProof
	RecordPlanPendingDateRules                      = planningcontract.RecordPlanPendingDateRules
	TaskDependency                                  = planningcontract.TaskDependency
	PlanActivityDependency                          = planningcontract.PlanActivityDependency
	RecordPlanSettings                              = planningcontract.RecordPlanSettings
	RecordPlanSettingsView                          = planningcontract.RecordPlanSettingsView
	RecordPlanNodeSchedule                          = planningcontract.RecordPlanNodeSchedule
	RecordPlanMilestone                             = planningcontract.RecordPlanMilestone
	RecordPlanDateRule                              = planningcontract.RecordPlanDateRule
	RecordPlanPlannedDuration                       = planningcontract.RecordPlanPlannedDuration
	RecordPlanAppliedDuration                       = planningcontract.RecordPlanAppliedDuration
	RecordPlanOptions                               = planningcontract.RecordPlanOptions
	RecordPlanCriticalPath                          = planningcontract.RecordPlanCriticalPath
	RecordPlanCriticalEdge                          = planningcontract.RecordPlanCriticalEdge
	RecordPlanRowCriticalPath                       = planningcontract.RecordPlanRowCriticalPath
	RecordPlanDeliverableConclusion                 = planningcontract.RecordPlanDeliverableConclusion
	RecordPlanGeneratedDeliverable                  = planningcontract.RecordPlanGeneratedDeliverable
	RecordPlanActivityRevisionResult                = planningcontract.RecordPlanActivityRevisionResult
	UpdateRecordPlanInput                           = planningcontract.UpdateRecordPlanInput
	UpdateRecordPlanTaskDependenciesInput           = planningcontract.UpdateRecordPlanTaskDependenciesInput
	RecordPlanTaskDependencyResult                  = planningcontract.RecordPlanTaskDependencyResult
	UpdateRecordPlanActivityDependenciesInput       = planningcontract.UpdateRecordPlanActivityDependenciesInput
	RecordPlanActivityDependencyResult              = planningcontract.RecordPlanActivityDependencyResult
	UpdateRecordPlanDateRulesInput                  = planningcontract.UpdateRecordPlanDateRulesInput
	UpdateRecordPlanDateRulesResult                 = planningcontract.UpdateRecordPlanDateRulesResult
	RecordNodeTask                                  = planningcontract.RecordNodeTask
	RecordNodeTasks                                 = planningcontract.RecordNodeTasks
	RecordTaskNodeBinding                           = planningcontract.RecordTaskNodeBinding
	SetRecordTaskNodeInput                          = planningcontract.SetRecordTaskNodeInput
	TaskTemplateScheduleInput                       = planningcontract.TaskTemplateScheduleInput
	TaskTemplateScheduleItem                        = planningcontract.TaskTemplateScheduleItem
	TaskTemplateSchedulePreview                     = planningcontract.TaskTemplateSchedulePreview
	TaskTemplateItemAssignments                     = planningcontract.TaskTemplateItemAssignments
	ApplyTaskTemplateInput                          = planningcontract.CreateTaskTemplateApplyInput
	RecordPlanBaselineSummary                       = planningcontract.RecordPlanBaselineSummary
	RecordPlanBaselineList                          = planningcontract.RecordPlanBaselineList
	RecordPlanBaselineRow                           = planningcontract.RecordPlanBaselineRow
	RecordPlanBaseline                              = planningcontract.RecordPlanBaseline
	CreateRecordPlanBaselineInput                   = planningcontract.CreateRecordPlanBaselineInput
	UpdateRecordPlanBaselineInput                   = planningcontract.UpdateRecordPlanBaselineInput
	BatchCreateRecordPlanBaselinesInput             = planningcontract.BatchCreateRecordPlanBaselinesInput
	BatchCreateRecordPlanBaselineItem               = planningcontract.BatchCreateRecordPlanBaselineItem
	BatchCreateRecordPlanBaselinesResult            = planningcontract.BatchCreateRecordPlanBaselinesResult
	CompareRecordPlanBaselinesInput                 = planningcontract.CompareRecordPlanBaselinesInput
	RecordPlanBaselineCompareSummary                = planningcontract.RecordPlanBaselineCompareSummary
	RecordPlanBaselineCompareRow                    = planningcontract.RecordPlanBaselineCompareRow
	RecordPlanBaselineCompareResult                 = planningcontract.RecordPlanBaselineCompareResult
	RecordPlanDraftRevision                         = planningcontract.RecordPlanDraftRevision
	RecordPlanDraftDates                            = planningcontract.RecordPlanDraftDates
	RecordPlanDraftEstimate                         = planningcontract.RecordPlanDraftEstimate
	RecordPlanScheduleChange                        = planningcontract.RecordPlanScheduleChange
	RecordPlanScheduleDuration                      = planningcontract.RecordPlanScheduleDuration
	RecordPlanScheduleInput                         = planningcontract.RecordPlanScheduleInput
	RecordPlanScheduleItem                          = planningcontract.RecordPlanScheduleItem
	RecordPlanSchedulePreview                       = planningcontract.RecordPlanSchedulePreview
	RecordPlanScheduleApplyResult                   = planningcontract.RecordPlanScheduleApplyResult
	ApplyRecordPlanScheduleInput                    = planningcontract.ApplyRecordPlanScheduleInput
	RecordPlanScheduleScope                         = planningcontract.RecordPlanScheduleScope
	RecordPlanScheduleScopePlan                     = planningcontract.RecordPlanScheduleScopePlan
	RecordPlanScheduleScopeActivity                 = planningcontract.RecordPlanScheduleScopeActivity
	CrossProjectPlanScheduleDuration                = planningcontract.CrossProjectPlanScheduleDuration
	CrossProjectPlanScheduleChange                  = planningcontract.CrossProjectPlanScheduleChange
	CrossProjectPlanScheduleInput                   = planningcontract.CrossProjectPlanScheduleInput
	CrossProjectPlanSchedulePreview                 = planningcontract.CrossProjectPlanSchedulePreview
	CrossProjectPlanSchedulePlanPreview             = planningcontract.CrossProjectPlanSchedulePlanPreview
	CrossProjectPlanScheduleItem                    = planningcontract.CrossProjectPlanScheduleItem
	ApplyCrossProjectPlanScheduleInput              = planningcontract.ApplyCrossProjectPlanScheduleInput
	CrossProjectPlanScheduleApplyResult             = planningcontract.CrossProjectPlanScheduleApplyResult
	CrossProjectPlanSchedulePlanResult              = planningcontract.CrossProjectPlanSchedulePlanResult
	CrossProjectPlanDependency                      = planningcontract.CrossProjectPlanDependency
	CrossProjectPlanDependencyQuery                 = planningcontract.CrossProjectPlanDependencyQuery
	CrossProjectPlanDependencyPage                  = planningcontract.CrossProjectPlanDependencyPage
	UpdateCrossProjectPlanDependencyInput           = planningcontract.UpdateCrossProjectPlanDependencyInput
	CrossProjectPlanDateRule                        = planningcontract.CrossProjectPlanDateRule
	CrossProjectPlanDateRuleQuery                   = planningcontract.CrossProjectPlanDateRuleQuery
	CrossProjectPlanDateRulePage                    = planningcontract.CrossProjectPlanDateRulePage
	UpdateCrossProjectPlanDateRuleInput             = planningcontract.UpdateCrossProjectPlanDateRuleInput
	RecordPlanCrossProjectDateRulePresetBinding     = planningcontract.RecordPlanCrossProjectDateRulePresetBinding
	ApplyRecordPlanCrossProjectDateRulePresetsInput = planningcontract.ApplyRecordPlanCrossProjectDateRulePresetsInput
	RecordPlanCrossProjectDateRulePresetsResult     = planningcontract.RecordPlanCrossProjectDateRulePresetsResult
)

// RecordPlan holds the projected plan tree, settings, critical path, and metadata for one work item.
type RecordPlan struct {
	RecordID                     string                                          `json:"recordId"`
	RecordRevision               int64                                           `json:"-"`
	WorkItemRevision             WorkItemRevision                                `json:"recordRevision"`
	CanEdit                      bool                                            `json:"canEdit"`
	CanPublishDirect             *bool                                           `json:"canPublishDirect,omitempty"`
	Settings                     RecordPlanSettingsView                          `json:"settings"`
	Rows                         []RecordPlanRow                                 `json:"rows"`
	Truncated                    bool                                            `json:"truncated,omitempty"`
	DateRules                    []RecordPlanDateRule                            `json:"dateRules,omitempty"`
	DateRulesOverridden          bool                                            `json:"dateRulesOverridden,omitempty"`
	CrossProjectDateRulePresets  []configmodel.ProjectCrossProjectDateRulePreset `json:"crossProjectDateRulePresets,omitempty"`
	PendingCrossProjectDateRules *RecordPlanPendingDateRules                     `json:"pendingCrossProjectDateRules,omitempty"`
	CriticalPath                 *RecordPlanCriticalPath                         `json:"criticalPath,omitempty"`
	Baseline                     *RecordPlanBaselineSummary                      `json:"baseline,omitempty"`
	BaselinePartial              bool                                            `json:"baselinePartial,omitempty"`
}

// RecordPlanRow represents one work-item or workflow-node row in a projected plan tree.
type RecordPlanRow struct {
	ID                          string                            `json:"id"`
	ParentID                    string                            `json:"parentId,omitempty"`
	RecordID                    string                            `json:"recordId"`
	RecordRevision              int64                             `json:"-"`
	WorkItemRevision            WorkItemRevision                  `json:"recordRevision,omitempty"`
	ActivityRevision            PlanActivityRevision              `json:"activityRevision,omitempty"`
	ScheduleRevision            planningcontract.ScheduleRevision `json:"scheduleRevision,omitempty"`
	NodeID                      string                            `json:"nodeId,omitempty"`
	MilestoneID                 string                            `json:"milestoneId,omitempty"`
	IsMilestone                 bool                              `json:"isMilestone,omitempty"`
	Kind                        string                            `json:"kind"`
	Title                       string                            `json:"title"`
	Status                      string                            `json:"status,omitempty"`
	StatusName                  string                            `json:"statusName,omitempty"`
	StatusCategory              string                            `json:"statusCategory,omitempty"`
	Schedule                    *Schedule                         `json:"schedule,omitempty"`
	BaseDurationWorkdays        *int                              `json:"baseDurationWorkdays,omitempty"`
	PlannedDurationWorkdays     *int                              `json:"plannedDurationWorkdays,omitempty"`
	PredecessorIDs              []string                          `json:"predecessorIds,omitempty"`
	TaskDependencies            []TaskDependency                  `json:"taskDependencies,omitempty"`
	CanEditTaskDependencies     bool                              `json:"canEditTaskDependencies,omitempty"`
	ActivityDependencies        []PlanActivityDependency          `json:"activityDependencies,omitempty"`
	CanEditActivityDependencies bool                              `json:"canEditActivityDependencies,omitempty"`
	CanEditDraftAssignees       bool                              `json:"canEditDraftAssignees,omitempty"`
	CanCoverTaskDates           bool                              `json:"canCoverTaskDates,omitempty"`
	CanEditMilestoneDue         bool                              `json:"canEditMilestoneDue,omitempty"`
	AssigneeIDs                 []string                          `json:"assigneeIds,omitempty"`
	PlanDeliverables            *RecordPlanDeliverableOptions     `json:"planDeliverables,omitempty"`
	GeneratedDeliverables       []RecordPlanGeneratedDeliverable  `json:"generatedDeliverables,omitempty"`
	ActualStartAt               *time.Time                        `json:"actualStartAt,omitempty"`
	ActualEndAt                 *time.Time                        `json:"actualEndAt,omitempty"`
	CriticalPath                *RecordPlanRowCriticalPath        `json:"criticalPath,omitempty"`
	BaselineSchedule            *Schedule                         `json:"baselineSchedule,omitempty"`
	ElementsTotal               *int                              `json:"elementsTotal,omitempty"`
	ElementsSatisfied           *int                              `json:"elementsSatisfied,omitempty"`
	nodeScheduleVisible         bool
	ElementsBlocking            *int `json:"elementsBlocking,omitempty"`
}

// RecordPlanDeliverableOptions describes configured deliverable fields and relations on a plan row.
type RecordPlanDeliverableOptions struct {
	Fields    []RecordPlanDeliverableField    `json:"fields,omitempty"`
	Relations []RecordPlanDeliverableRelation `json:"relations,omitempty"`
}

// RecordPlanDeliverableField describes one deliverable field option on a plan row.
type RecordPlanDeliverableField struct {
	configmodel.Field
	Value   json.RawMessage `json:"value,omitempty"`
	CanEdit bool            `json:"canEdit"`
}

// RecordPlanDeliverableRelation describes one deliverable relation port on a plan row.
type RecordPlanDeliverableRelation struct {
	configmodel.ProjectPlanDeliverableRelation
	Name         string                                  `json:"name"`
	TargetTypeID string                                  `json:"targetTypeId"`
	Targets      []crossspacecontract.RecordLinkEndpoint `json:"targets"`
	CanEdit      bool                                    `json:"canEdit"`
}

// TaskTemplateCatalog lists visible project task templates at the current config revision.
type TaskTemplateCatalog struct {
	Items                  []configmodel.TaskTemplate `json:"items"`
	ConfigRevision         int64                      `json:"configRevision"`
	UnavailableTemplateIDs []string                   `json:"unavailableTemplateIds,omitempty"`
}

// ApplyTaskTemplateResult reports the applied task template and created tasks.
type ApplyTaskTemplateResult struct {
	Items            []workitemcontract.Record `json:"items"`
	CalendarRevision *int64                    `json:"calendarRevision,omitempty"`
}

const (
	NodeScheduleModeNodeTotal = planningcontract.NodeScheduleModeNodeTotal
	NodeScheduleModePerPerson = planningcontract.NodeScheduleModePerPerson
	NodeScheduleModeDynamic   = planningcontract.NodeScheduleModeDynamic
)

const tenantManagePermission = "tenant.manage"

var configIdentifier = validate.ConfigIdentifierPattern

// WorkTimeCollaborators supplies transaction-bound authorization, idempotency
// receipt persistence, and outbox emission owned by peer bounded contexts.
// Every callback executes inside the caller's active *sql.Tx so locks, receipts,
// outbox events, and work-time ledger writes commit or roll back atomically.
type WorkTimeCollaborators struct {
	AuthorizeRecordRead       func(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID string) error
	AuthorizeSummaryRead      func(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID, nodeID string) (recordTypeID string, err error)
	AuthorizeWrite            func(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID string) (validateCreateNode func(ctx context.Context, nodeID string) error, err error)
	LookupIdempotency         func(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, key string, digest [sha256.Size]byte) (response []byte, found bool, err error)
	SaveIdempotency           func(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, key string, digest [sha256.Size]byte, response any) error
	AppendWorkTimeEntryOutbox func(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID, projectID, recordID, entryID string, revision int64, eventType string) error
}

// ServiceOption configures optional planning domain collaborators.
type ServiceOption func(*Service)

// WithProjectEvents attaches the transaction-bound project event/outbox writer.
func WithProjectEvents(writer planningcontract.ProjectEventWriter) ServiceOption {
	return func(s *Service) {
		s.projectEvents = writer
	}
}

// WithDateRuleBindingsCollaborators attaches read-only peer activity
// verification collaborators for cross-project date-rule bindings.
func WithDateRuleBindingsCollaborators(collaborators planningcontract.DateRuleBindingsCollaborators) ServiceOption {
	return func(s *Service) {
		s.dateRuleBindings = collaborators
	}
}

// WithPersonalPlanCollaborators attaches read-only work-item, node-flow, and
// dynamic task projection collaborators for record node personal plans.
func WithPersonalPlanCollaborators(collaborators planningcontract.PersonalPlanCollaborators) ServiceOption {
	return func(s *Service) {
		s.personalPlan = collaborators
	}
}

// WithWorkItemWriter attaches transaction-bound workitem domain contracts used
// by planning core commands (task template creation, plan activity revision
// updates, node flow reads, and link creation).
func WithWorkItemWriter(writer workitemcontract.Writer) ServiceOption {
	return func(s *Service) {
		s.workItem = writer
	}
}

// WithAutomationWriter sets the transaction-bound plan date projection writer.
func WithAutomationWriter(writer automationcontract.Writer) ServiceOption {
	return func(s *Service) { s.automationDates = writer }
}

// Service owns the planning bounded context's regional holiday calendars,
// tenant work calendars, planning teams, work-time entry ledgers, project
// cross-project date-rule bindings, work-item node personal plans, task
// templates, node task bindings, plan trees, dependencies, date rules, and
// plan baselines.
type Service struct {
	automationDates automationcontract.Writer
	*HolidayCalendarService
	tx               *platformdb.TxManager
	workTime         WorkTimeCollaborators
	projectEvents    planningcontract.ProjectEventWriter
	dateRuleBindings planningcontract.DateRuleBindingsCollaborators
	personalPlan     planningcontract.PersonalPlanCollaborators
	workItemMu       sync.RWMutex
	workItem         workitemcontract.Writer
}

// BindWorkItemPipeline wires or updates the workitem transactional pipeline
// after composition breaks the workitem <-> planning initialization cycle.
func (s *Service) BindWorkItemPipeline(pipeline workitemcontract.RecordPipeline) {
	if s == nil || pipeline == nil {
		return
	}
	s.workItemMu.Lock()
	s.workItem.RecordPipeline = pipeline
	s.workItemMu.Unlock()
}

// BindWorkItemWriter replaces the full workitem writer contract on s.
func (s *Service) BindWorkItemWriter(writer workitemcontract.Writer) {
	if s == nil {
		return
	}
	s.workItemMu.Lock()
	s.workItem = writer
	s.workItemMu.Unlock()
}

func (s *Service) workItemWriter() workitemcontract.Writer {
	s.workItemMu.RLock()
	writer := s.workItem
	s.workItemMu.RUnlock()
	return writer
}

// Writer returns the transaction-bound planningkit.Writer backed by s.
func (s *Service) Writer() planningcontract.Writer {
	return planningcontract.Writer{
		DateRuleBindings: s.DateRuleBindingsWriter(),
		PlanCore:         planCoreWriter{service: s},
	}
}

// NewService constructs a planning Service backed by tx and collaborators.
func NewService(tx *platformdb.TxManager, workTime WorkTimeCollaborators, opts ...ServiceOption) *Service {
	svc := &Service{
		HolidayCalendarService: NewHolidayCalendarService(tx),
		tx:                     tx,
		workTime:               workTime,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(svc)
		}
	}
	return svc
}

func applicationOperationForbidden() error {
	return errs.Forbidden(errs.CodeApplicationOperationDenied, "应用身份不能执行此操作")
}

func actorMemberID(actor planningcontract.Actor) string {
	if actor.IsApplication() {
		return ""
	}
	return actor.MemberID()
}

func projectRoleAccessTx(ctx context.Context, tx *sql.Tx, actor planningcontract.Actor, projectID string, lock bool) (int64, string, error) {
	return authzread.ProjectRoleAccess(ctx, tx, actor.Subject, projectID, lock)
}

func projectAccessWithRoleTx(ctx context.Context, tx *sql.Tx, actor planningcontract.Actor, projectID string, write bool) (int64, string, error) {
	revision, role, err := projectRoleAccessTx(ctx, tx, actor, projectID, write)
	if err == nil && write && role == "viewer" {
		err = errs.Forbidden("project_read_only", "当前成员没有项目写权限")
	}
	return revision, role, err
}

func requireConfigAdminTx(ctx context.Context, tx *sql.Tx, actor planningcontract.Actor, projectID string, write bool) (int64, error) {
	return authzread.RequireConfigAdmin(ctx, tx, actor.Subject, projectID, write)
}

func (s *Service) appendProjectEvent(ctx context.Context, tx *sql.Tx, actor planningcontract.Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error {
	if s.projectEvents == nil {
		return errors.New("planning project event writer is not configured")
	}
	return s.projectEvents.AppendProjectEvent(ctx, tx, actor, projectID, eventType, resourceType, resourceID, revision, details)
}

func requireMemberIdentity(subject authz.Subject) error {
	if subject.Kind() == authz.Installation || subject.Kind() == authz.Delegated {
		return errs.Forbidden(errs.CodeApplicationOperationDenied, "该操作仅限成员使用")
	}
	if subject.Kind() != authz.Member {
		return errs.Forbidden(errs.CodeTenantMembershipRequired, "需要组织成员权限")
	}
	return nil
}

func tenantAdminRequired() error {
	return errs.Forbidden("tenant_admin_required", "需要租户管理员权限")
}

func requireTenantAdminTx(ctx context.Context, tx *sql.Tx, subject authz.Subject) error {
	if subject.Kind() != authz.Member || subject.MemberID() == "" {
		return tenantAdminRequired()
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_admins a
		JOIN tenant_members m ON (m.tenant_id, m.id) = (a.tenant_id, a.member_id)
		LEFT JOIN users u ON u.id = m.user_id
		WHERE a.tenant_id = $1 AND a.member_id = $2 AND m.disabled_at IS NULL
		AND (m.user_id IS NULL OR u.status = 'active'))`,
		subject.TenantID(), subject.MemberID()).Scan(&allowed)
	if err == nil && !allowed {
		return tenantAdminRequired()
	}
	return err
}

func requireTenantManagementTx(ctx context.Context, tx *sql.Tx, subject authz.Subject) error {
	if err := requireTenantAdminTx(ctx, tx, subject); err != nil {
		return err
	}
	_, err := authz.NewTenantContext(tx, subject, subject.TenantID(), tenantManagePermission)
	return err
}

func lockTenantDirectoryTx(ctx context.Context, tx *sql.Tx, tenantID string, exclusive bool) error {
	var id string
	var err error
	if exclusive {
		err = tx.QueryRowContext(ctx, `SELECT id FROM tenants WHERE id = $1 FOR NO KEY UPDATE`, tenantID).Scan(&id)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT id FROM tenants WHERE id = $1 FOR SHARE`, tenantID).Scan(&id)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return errs.NotFound("tenant_not_found", "组织不存在或无法访问")
	}
	return err
}

func requireTenantManagementWriteTx(ctx context.Context, tx *sql.Tx, subject authz.Subject) error {
	if err := lockTenantDirectoryTx(ctx, tx, subject.TenantID(), false); err != nil {
		return err
	}
	return requireTenantManagementTx(ctx, tx, subject)
}

func requireSpaceReadTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, spaceID string) error {
	if err := requireMemberIdentity(subject); err != nil {
		return err
	}
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM active_spaces s
		JOIN space_effective_members m ON (m.tenant_id, m.space_id) = (s.tenant_id, s.id)
		WHERE (s.tenant_id, s.id, m.member_id) = ($1, $2, $3))`,
		subject.TenantID(), spaceID, subject.MemberID()).Scan(&exists)
	if err != nil {
		return err
	}
	if !exists {
		return errs.NotFound("space_not_found", "空间不存在或无法访问")
	}
	return nil
}

func validScheduleDate(value string) bool { return validate.ValidScheduleDate(value) }

func configText(value string, maxRunes int) bool { return validate.ConfigText(value, maxRunes) }

func validDefinitionIDs(ids []string, limit int) bool {
	return validate.ValidDefinitionIDs(ids, limit)
}

func sortedDifference(all, other []string) []string {
	var difference []string
	for _, id := range all {
		if _, exists := slices.BinarySearch(other, id); !exists {
			difference = append(difference, id)
		}
	}
	return difference
}

func sliceOrEmpty[T any](items []T) []T { return validate.SliceOrEmpty(items) }

type scanner interface {
	Scan(dest ...any) error
}

func scanRows[T any](rows *sql.Rows, queryErr error, scan func(scanner) (T, error)) ([]T, error) {
	if queryErr != nil {
		return nil, queryErr
	}
	defer rows.Close()
	var items []T
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func indexBy[T any](items []T, key func(T) string) map[string]T {
	result := make(map[string]T, len(items))
	for _, item := range items {
		result[key(item)] = item
	}
	return result
}

func invalid(code, message string) error  { return errs.Invalid(code, message) }
func missing(code, message string) error  { return errs.NotFound(code, message) }
func conflict(code, message string) error { return errs.Conflict(code, message) }
func forbidden(code, message string) error {
	return errs.Forbidden(code, message)
}
func unauthorized(code, message string) error {
	return &errs.Error{Status: http.StatusUnauthorized, Code: code, Message: message}
}
func invisibleRecord() error { return missing("record_not_found", "工作项不存在或无法访问") }
func recordActionForbidden() error {
	return forbidden("record_action_forbidden", "当前身份没有此工作项类型的操作权限")
}

func invalidApplicationToken() error {
	return unauthorized("invalid_token", "应用访问令牌无效或已过期")
}

func validSchedule(schedule *Schedule) bool {
	if schedule == nil {
		return true
	}
	if !validScheduleDate(schedule.StartDate) || !validScheduleDate(schedule.DueDate) {
		return false
	}
	if schedule.StartDate != "" && schedule.DueDate != "" && schedule.StartDate > schedule.DueDate {
		return false
	}
	if schedule.EstimateMinutes != nil && (*schedule.EstimateMinutes < 0 || *schedule.EstimateMinutes > 1000000) {
		return false
	}
	return true
}

func statusCategory(workflow *configmodel.Workflow, statusID string) string {
	if workflow != nil {
		for _, status := range workflow.Statuses {
			if status.ID == statusID {
				return status.Category
			}
		}
	}
	switch statusID {
	case "todo":
		return "todo"
	case "done":
		return "done"
	default:
		return "in_progress"
	}
}

func validWorkItemID(id string) bool {
	return planningcontract.ValidWorkItemID(id)
}

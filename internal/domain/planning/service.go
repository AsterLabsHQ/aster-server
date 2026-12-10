package planning

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/planningkit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/workitemkit"
)

// Type aliases re-export the shared L2 planningkit contracts on domain/planning.
type (
	Actor                                           = planningkit.Actor
	CrossProjectPlanEndpoint                        = planningkit.CrossProjectPlanEndpoint
	CrossProjectPlanReference                       = planningkit.CrossProjectPlanReference
	ProjectCrossProjectDateRuleSlot                 = planningkit.ProjectCrossProjectDateRuleSlot
	CrossProjectDateRuleBinding                     = planningkit.CrossProjectDateRuleBinding
	ProjectCrossProjectDateRuleBinding              = planningkit.ProjectCrossProjectDateRuleBinding
	ProjectCrossProjectDateRuleBindings             = planningkit.ProjectCrossProjectDateRuleBindings
	ReplaceProjectCrossProjectDateRuleBindingsInput = planningkit.ReplaceProjectCrossProjectDateRuleBindingsInput
	DateRuleBindingVersion                          = planningkit.DateRuleBindingVersion
	WorkItemRevision                                = planningkit.WorkItemRevision
	NodePersonalPlanRevision                        = planningkit.NodePersonalPlanRevision
	Schedule                                        = planningkit.Schedule
	RecordNodeDynamicPlan                           = planningkit.RecordNodeDynamicPlan
	RecordNodePersonalPlan                          = planningkit.RecordNodePersonalPlan
	UpdateRecordNodePersonalPlanInput               = planningkit.UpdateRecordNodePersonalPlanInput
	ProjectEventWriter                              = planningkit.ProjectEventWriter
	ProjectEventWriterFunc                          = planningkit.ProjectEventWriterFunc
	DateRuleBindingsWriter                          = planningkit.DateRuleBindingsWriter
	DateRuleBindingsCollaborators                   = planningkit.DateRuleBindingsCollaborators
	PersonalPlanContext                             = planningkit.PersonalPlanContext
	PersonalPlanCollaborators                       = planningkit.PersonalPlanCollaborators
	PlanSettingsRevision                            = planningkit.PlanSettingsRevision
	PlanActivityRevision                            = planningkit.PlanActivityRevision
	RecordTaskNodeBindingRevision                   = planningkit.RecordTaskNodeBindingRevision
	PendingDateRuleRevision                         = planningkit.PendingDateRuleRevision
	RecordPlanPendingDateRuleProof                  = planningkit.RecordPlanPendingDateRuleProof
	RecordPlanPendingDateRules                      = planningkit.RecordPlanPendingDateRules
	TaskDependency                                  = planningkit.TaskDependency
	PlanActivityDependency                          = planningkit.PlanActivityDependency
	RecordPlanSettings                              = planningkit.RecordPlanSettings
	RecordPlanSettingsView                          = planningkit.RecordPlanSettingsView
	RecordPlanNodeSchedule                          = planningkit.RecordPlanNodeSchedule
	RecordPlanMilestone                             = planningkit.RecordPlanMilestone
	RecordPlanDateRule                              = planningkit.RecordPlanDateRule
	RecordPlanPlannedDuration                       = planningkit.RecordPlanPlannedDuration
	RecordPlanAppliedDuration                       = planningkit.RecordPlanAppliedDuration
	RecordPlanOptions                               = planningkit.RecordPlanOptions
	RecordPlanCriticalPath                          = planningkit.RecordPlanCriticalPath
	RecordPlanCriticalEdge                          = planningkit.RecordPlanCriticalEdge
	RecordPlanRowCriticalPath                       = planningkit.RecordPlanRowCriticalPath
	RecordPlanDeliverableConclusion                 = planningkit.RecordPlanDeliverableConclusion
	RecordPlanGeneratedDeliverable                  = planningkit.RecordPlanGeneratedDeliverable
	RecordPlanActivityRevisionResult                = planningkit.RecordPlanActivityRevisionResult
	UpdateRecordPlanInput                           = planningkit.UpdateRecordPlanInput
	UpdateRecordPlanTaskDependenciesInput           = planningkit.UpdateRecordPlanTaskDependenciesInput
	RecordPlanTaskDependencyResult                  = planningkit.RecordPlanTaskDependencyResult
	UpdateRecordPlanActivityDependenciesInput       = planningkit.UpdateRecordPlanActivityDependenciesInput
	RecordPlanActivityDependencyResult              = planningkit.RecordPlanActivityDependencyResult
	UpdateRecordPlanDateRulesInput                  = planningkit.UpdateRecordPlanDateRulesInput
	UpdateRecordPlanDateRulesResult                 = planningkit.UpdateRecordPlanDateRulesResult
	RecordNodeTask                                  = planningkit.RecordNodeTask
	RecordNodeTasks                                 = planningkit.RecordNodeTasks
	RecordTaskNodeBinding                           = planningkit.RecordTaskNodeBinding
	SetRecordTaskNodeInput                          = planningkit.SetRecordTaskNodeInput
	TaskTemplateScheduleInput                       = planningkit.TaskTemplateScheduleInput
	TaskTemplateScheduleItem                        = planningkit.TaskTemplateScheduleItem
	TaskTemplateSchedulePreview                     = planningkit.TaskTemplateSchedulePreview
	TaskTemplateItemAssignments                     = planningkit.TaskTemplateItemAssignments
	ApplyTaskTemplateInput                          = planningkit.CreateTaskTemplateApplyInput
	RecordPlanBaselineSummary                       = planningkit.RecordPlanBaselineSummary
	RecordPlanBaselineList                          = planningkit.RecordPlanBaselineList
	RecordPlanBaselineRow                           = planningkit.RecordPlanBaselineRow
	RecordPlanBaseline                              = planningkit.RecordPlanBaseline
	CreateRecordPlanBaselineInput                   = planningkit.CreateRecordPlanBaselineInput
	UpdateRecordPlanBaselineInput                   = planningkit.UpdateRecordPlanBaselineInput
	BatchCreateRecordPlanBaselinesInput             = planningkit.BatchCreateRecordPlanBaselinesInput
	BatchCreateRecordPlanBaselineItem               = planningkit.BatchCreateRecordPlanBaselineItem
	BatchCreateRecordPlanBaselinesResult            = planningkit.BatchCreateRecordPlanBaselinesResult
	CompareRecordPlanBaselinesInput                 = planningkit.CompareRecordPlanBaselinesInput
	RecordPlanBaselineCompareSummary                = planningkit.RecordPlanBaselineCompareSummary
	RecordPlanBaselineCompareRow                    = planningkit.RecordPlanBaselineCompareRow
	RecordPlanBaselineCompareResult                 = planningkit.RecordPlanBaselineCompareResult
	RecordPlanDraftRevision                         = planningkit.RecordPlanDraftRevision
	RecordPlanDraftDates                            = planningkit.RecordPlanDraftDates
	RecordPlanDraftEstimate                         = planningkit.RecordPlanDraftEstimate
	RecordPlanScheduleChange                        = planningkit.RecordPlanScheduleChange
	RecordPlanScheduleDuration                      = planningkit.RecordPlanScheduleDuration
	RecordPlanScheduleInput                         = planningkit.RecordPlanScheduleInput
	RecordPlanScheduleItem                          = planningkit.RecordPlanScheduleItem
	RecordPlanSchedulePreview                       = planningkit.RecordPlanSchedulePreview
	RecordPlanScheduleApplyResult                   = planningkit.RecordPlanScheduleApplyResult
	ApplyRecordPlanScheduleInput                    = planningkit.ApplyRecordPlanScheduleInput
	RecordPlanScheduleScope                         = planningkit.RecordPlanScheduleScope
	RecordPlanScheduleScopePlan                     = planningkit.RecordPlanScheduleScopePlan
	RecordPlanScheduleScopeActivity                 = planningkit.RecordPlanScheduleScopeActivity
	CrossProjectPlanScheduleDuration                = planningkit.CrossProjectPlanScheduleDuration
	CrossProjectPlanScheduleChange                  = planningkit.CrossProjectPlanScheduleChange
	CrossProjectPlanScheduleInput                   = planningkit.CrossProjectPlanScheduleInput
	CrossProjectPlanSchedulePreview                 = planningkit.CrossProjectPlanSchedulePreview
	CrossProjectPlanSchedulePlanPreview             = planningkit.CrossProjectPlanSchedulePlanPreview
	CrossProjectPlanScheduleItem                    = planningkit.CrossProjectPlanScheduleItem
	ApplyCrossProjectPlanScheduleInput              = planningkit.ApplyCrossProjectPlanScheduleInput
	CrossProjectPlanScheduleApplyResult             = planningkit.CrossProjectPlanScheduleApplyResult
	CrossProjectPlanSchedulePlanResult              = planningkit.CrossProjectPlanSchedulePlanResult
	CrossProjectPlanDependency                      = planningkit.CrossProjectPlanDependency
	CrossProjectPlanDependencyQuery                 = planningkit.CrossProjectPlanDependencyQuery
	CrossProjectPlanDependencyPage                  = planningkit.CrossProjectPlanDependencyPage
	UpdateCrossProjectPlanDependencyInput           = planningkit.UpdateCrossProjectPlanDependencyInput
	CrossProjectPlanDateRule                        = planningkit.CrossProjectPlanDateRule
	CrossProjectPlanDateRuleQuery                   = planningkit.CrossProjectPlanDateRuleQuery
	CrossProjectPlanDateRulePage                    = planningkit.CrossProjectPlanDateRulePage
	UpdateCrossProjectPlanDateRuleInput             = planningkit.UpdateCrossProjectPlanDateRuleInput
	RecordPlanCrossProjectDateRulePresetBinding     = planningkit.RecordPlanCrossProjectDateRulePresetBinding
	ApplyRecordPlanCrossProjectDateRulePresetsInput = planningkit.ApplyRecordPlanCrossProjectDateRulePresetsInput
	RecordPlanCrossProjectDateRulePresetsResult     = planningkit.RecordPlanCrossProjectDateRulePresetsResult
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
	ID                          string                           `json:"id"`
	ParentID                    string                           `json:"parentId,omitempty"`
	RecordID                    string                           `json:"recordId"`
	RecordRevision              int64                            `json:"-"`
	WorkItemRevision            WorkItemRevision                 `json:"recordRevision,omitempty"`
	ActivityRevision            PlanActivityRevision             `json:"activityRevision,omitempty"`
	NodeID                      string                           `json:"nodeId,omitempty"`
	MilestoneID                 string                           `json:"milestoneId,omitempty"`
	IsMilestone                 bool                             `json:"isMilestone,omitempty"`
	Kind                        string                           `json:"kind"`
	Title                       string                           `json:"title"`
	Status                      string                           `json:"status,omitempty"`
	StatusName                  string                           `json:"statusName,omitempty"`
	StatusCategory              string                           `json:"statusCategory,omitempty"`
	Schedule                    *Schedule                        `json:"schedule,omitempty"`
	BaseDurationWorkdays        *int                             `json:"baseDurationWorkdays,omitempty"`
	PlannedDurationWorkdays     *int                             `json:"plannedDurationWorkdays,omitempty"`
	PredecessorIDs              []string                         `json:"predecessorIds,omitempty"`
	TaskDependencies            []TaskDependency                 `json:"taskDependencies,omitempty"`
	CanEditTaskDependencies     bool                             `json:"canEditTaskDependencies,omitempty"`
	ActivityDependencies        []PlanActivityDependency         `json:"activityDependencies,omitempty"`
	CanEditActivityDependencies bool                             `json:"canEditActivityDependencies,omitempty"`
	CanEditDraftAssignees       bool                             `json:"canEditDraftAssignees,omitempty"`
	CanCoverTaskDates           bool                             `json:"canCoverTaskDates,omitempty"`
	CanEditMilestoneDue         bool                             `json:"canEditMilestoneDue,omitempty"`
	AssigneeIDs                 []string                         `json:"assigneeIds,omitempty"`
	PlanDeliverables            *RecordPlanDeliverableOptions    `json:"planDeliverables,omitempty"`
	GeneratedDeliverables       []RecordPlanGeneratedDeliverable `json:"generatedDeliverables,omitempty"`
	ActualStartAt               *time.Time                       `json:"actualStartAt,omitempty"`
	ActualEndAt                 *time.Time                       `json:"actualEndAt,omitempty"`
	CriticalPath                *RecordPlanRowCriticalPath       `json:"criticalPath,omitempty"`
	BaselineSchedule            *Schedule                        `json:"baselineSchedule,omitempty"`
	ElementsTotal               *int                             `json:"elementsTotal,omitempty"`
	ElementsSatisfied           *int                             `json:"elementsSatisfied,omitempty"`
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
	Name         string                             `json:"name"`
	TargetTypeID string                             `json:"targetTypeId"`
	Targets      []crossspacekit.RecordLinkEndpoint `json:"targets"`
	CanEdit      bool                               `json:"canEdit"`
}

// TaskTemplateCatalog lists visible project task templates at the current config revision.
type TaskTemplateCatalog struct {
	Items                  []configmodel.TaskTemplate `json:"items"`
	ConfigRevision         int64                      `json:"configRevision"`
	UnavailableTemplateIDs []string                   `json:"unavailableTemplateIds,omitempty"`
}

// ApplyTaskTemplateResult reports the applied task template and created tasks.
type ApplyTaskTemplateResult struct {
	Items            []workitemkit.Record `json:"items"`
	CalendarRevision *int64               `json:"calendarRevision,omitempty"`
}

const (
	NodeScheduleModeNodeTotal = planningkit.NodeScheduleModeNodeTotal
	NodeScheduleModePerPerson = planningkit.NodeScheduleModePerPerson
	NodeScheduleModeDynamic   = planningkit.NodeScheduleModeDynamic

	tenantMemberActiveSQL = `EXISTS (SELECT 1 FROM tenant_members tm LEFT JOIN users u ON u.id = tm.user_id
		WHERE tm.tenant_id = $1 AND tm.id = $2 AND tm.disabled_at IS NULL AND (tm.user_id IS NULL OR u.status = 'active'))`

	projectRoleAccessReadSQL = `SELECT COALESCE(p.current_config_revision, 0), m.role
		FROM projects p
		JOIN project_members m ON (m.tenant_id, m.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND p.id = $3 AND project_scope_is_active(p.tenant_id, p.id)
		AND m.member_id = $2 AND ` + tenantMemberActiveSQL

	projectRoleAccessLockSQL = projectRoleAccessReadSQL + ` FOR UPDATE OF p, m`
)

const tenantManagePermission = "tenant.manage"

var configIdentifier = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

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
func WithProjectEvents(writer planningkit.ProjectEventWriter) ServiceOption {
	return func(s *Service) {
		s.projectEvents = writer
	}
}

// WithDateRuleBindingsCollaborators attaches read-only peer activity
// verification collaborators for cross-project date-rule bindings.
func WithDateRuleBindingsCollaborators(collaborators planningkit.DateRuleBindingsCollaborators) ServiceOption {
	return func(s *Service) {
		s.dateRuleBindings = collaborators
	}
}

// WithPersonalPlanCollaborators attaches read-only work-item, node-flow, and
// dynamic task projection collaborators for record node personal plans.
func WithPersonalPlanCollaborators(collaborators planningkit.PersonalPlanCollaborators) ServiceOption {
	return func(s *Service) {
		s.personalPlan = collaborators
	}
}

// WithWorkItemWriter attaches transaction-bound workitem domain contracts used
// by planning core commands (task template creation, plan activity revision
// updates, node flow reads, and link creation).
func WithWorkItemWriter(writer workitemkit.Writer) ServiceOption {
	return func(s *Service) {
		s.workItem = writer
	}
}

// Service owns the planning bounded context's regional holiday calendars,
// tenant work calendars, planning teams, work-time entry ledgers, project
// cross-project date-rule bindings, work-item node personal plans, task
// templates, node task bindings, plan trees, dependencies, date rules, and
// plan baselines.
type Service struct {
	*HolidayCalendarService
	tx               *platformdb.TxManager
	workTime         WorkTimeCollaborators
	projectEvents    planningkit.ProjectEventWriter
	dateRuleBindings planningkit.DateRuleBindingsCollaborators
	personalPlan     planningkit.PersonalPlanCollaborators
	workItemMu       sync.RWMutex
	workItem         workitemkit.Writer
}

// BindWorkItemPipeline wires or updates the workitem transactional pipeline
// after composition breaks the workitem <-> planning initialization cycle.
func (s *Service) BindWorkItemPipeline(pipeline workitemkit.RecordPipeline) {
	if s == nil || pipeline == nil {
		return
	}
	s.workItemMu.Lock()
	s.workItem.RecordPipeline = pipeline
	s.workItemMu.Unlock()
}

// BindWorkItemWriter replaces the full workitem writer contract on s.
func (s *Service) BindWorkItemWriter(writer workitemkit.Writer) {
	if s == nil {
		return
	}
	s.workItemMu.Lock()
	s.workItem = writer
	s.workItemMu.Unlock()
}

func (s *Service) workItemWriter() workitemkit.Writer {
	s.workItemMu.RLock()
	writer := s.workItem
	s.workItemMu.RUnlock()
	return writer
}

// Writer returns the transaction-bound planningkit.Writer backed by s.
func (s *Service) Writer() planningkit.Writer {
	return planningkit.Writer{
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

func actorMemberID(actor planningkit.Actor) string {
	if actor.IsApplication() {
		return ""
	}
	return actor.MemberID()
}

func projectRoleAccessTx(ctx context.Context, tx *sql.Tx, actor planningkit.Actor, projectID string, lock bool) (int64, string, error) {
	if actor.IsApplication() {
		return 0, "", applicationOperationForbidden()
	}
	var revision int64
	var role string
	var err error
	if lock {
		err = tx.QueryRowContext(ctx, projectRoleAccessLockSQL, actor.TenantID(), actor.MemberID(), projectID).Scan(&revision, &role)
	} else {
		err = tx.QueryRowContext(ctx, projectRoleAccessReadSQL, actor.TenantID(), actor.MemberID(), projectID).Scan(&revision, &role)
	}
	if err == nil && lock {
		// The lock might have waited for a member or space lifecycle change after taking its statement snapshot.
		var active bool
		err = tx.QueryRowContext(ctx, `SELECT project_scope_is_active($1,$3) AND `+tenantMemberActiveSQL,
			actor.TenantID(), actor.MemberID(), projectID).Scan(&active)
		if err == nil && !active {
			err = sql.ErrNoRows
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", errs.NotFound("project_not_found", "项目不存在或无法访问")
	}
	return revision, role, err
}

func projectAccessWithRoleTx(ctx context.Context, tx *sql.Tx, actor planningkit.Actor, projectID string, write bool) (int64, string, error) {
	revision, role, err := projectRoleAccessTx(ctx, tx, actor, projectID, write)
	if err == nil && write && role == "viewer" {
		err = errs.Forbidden("project_read_only", "当前成员没有项目写权限")
	}
	return revision, role, err
}

func requireConfigAdminTx(ctx context.Context, tx *sql.Tx, actor planningkit.Actor, projectID string, write bool) (int64, error) {
	revision, role, err := projectAccessWithRoleTx(ctx, tx, actor, projectID, write)
	if err != nil {
		return 0, err
	}
	if role != "admin" {
		return 0, errs.Forbidden("project_admin_required", "需要项目管理员权限")
	}
	return revision, nil
}

func (s *Service) appendProjectEvent(ctx context.Context, tx *sql.Tx, actor planningkit.Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error {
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

func validScheduleDate(value string) bool {
	if value == "" {
		return true
	}
	date, err := time.Parse(time.DateOnly, value)
	return err == nil && date.Year() > 0 && date.Format(time.DateOnly) == value
}

func configText(value string, maxRunes int) bool {
	return strings.TrimSpace(value) != "" && !strings.ContainsRune(value, 0) && utf8.RuneCountInString(value) <= maxRunes
}

func validDefinitionIDs(ids []string, limit int) bool {
	if len(ids) > limit {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !configIdentifier.MatchString(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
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

func sliceOrEmpty[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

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
	return planningkit.ValidWorkItemID(id)
}

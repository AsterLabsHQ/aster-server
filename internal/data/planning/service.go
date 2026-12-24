package planning

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"slices"
	"sync"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

type (
	CrossProjectPlanEndpoint                        = planningmodel.CrossProjectPlanEndpoint
	CrossProjectPlanReference                       = planningmodel.CrossProjectPlanReference
	ProjectCrossProjectDateRuleSlot                 = planningmodel.ProjectCrossProjectDateRuleSlot
	CrossProjectDateRuleBinding                     = planningmodel.CrossProjectDateRuleBinding
	ProjectCrossProjectDateRuleBinding              = planningmodel.ProjectCrossProjectDateRuleBinding
	ProjectCrossProjectDateRuleBindings             = planningmodel.ProjectCrossProjectDateRuleBindings
	ReplaceProjectCrossProjectDateRuleBindingsInput = planningmodel.ReplaceProjectCrossProjectDateRuleBindingsInput
	DateRuleBindingVersion                          = planningmodel.DateRuleBindingVersion
	NodePersonalPlanRevision                        = planningmodel.NodePersonalPlanRevision
	RecordNodeDynamicPlan                           = planningmodel.RecordNodeDynamicPlan
	RecordNodePersonalPlan                          = planningmodel.RecordNodePersonalPlan
	UpdateRecordNodePersonalPlanInput               = planningmodel.UpdateRecordNodePersonalPlanInput
	ProjectEventWriter                              = planningtx.ProjectEventWriter
	ProjectEventWriterFunc                          = planningtx.ProjectEventWriterFunc
	DateRuleBindingsWriter                          = planningtx.DateRuleBindingsWriter
	DateRuleBindingsCollaborators                   = planningtx.DateRuleBindingsCollaborators
	PersonalPlanContext                             = planningmodel.PersonalPlanContext
	PersonalPlanCollaborators                       = planningtx.PersonalPlanCollaborators
	PlanSettingsRevision                            = planningmodel.PlanSettingsRevision
	RecordTaskNodeBindingRevision                   = planningmodel.RecordTaskNodeBindingRevision
	RecordPlanPendingDateRuleProof                  = planningmodel.RecordPlanPendingDateRuleProof
	RecordPlanNodeSchedule                          = planningmodel.RecordPlanNodeSchedule
	RecordPlanMilestone                             = planningmodel.RecordPlanMilestone
	RecordPlanAppliedDuration                       = planningmodel.RecordPlanAppliedDuration
	RecordPlanCriticalEdge                          = planningmodel.RecordPlanCriticalEdge
	RecordPlanDeliverableConclusion                 = planningmodel.RecordPlanDeliverableConclusion
	RecordNodeTask                                  = planningmodel.RecordNodeTask
	TaskTemplateScheduleItem                        = planningmodel.TaskTemplateScheduleItem
	TaskTemplateItemAssignments                     = planningmodel.TaskTemplateItemAssignments
	RecordPlanBaselineRow                           = planningmodel.RecordPlanBaselineRow
	BatchCreateRecordPlanBaselineItem               = planningmodel.BatchCreateRecordPlanBaselineItem
	RecordPlanBaselineCompareSummary                = planningmodel.RecordPlanBaselineCompareSummary
	RecordPlanBaselineCompareRow                    = planningmodel.RecordPlanBaselineCompareRow
	RecordPlanScheduleChange                        = planningmodel.RecordPlanScheduleChange
	RecordPlanScheduleItem                          = planningmodel.RecordPlanScheduleItem
	RecordPlanScheduleScopePlan                     = planningmodel.RecordPlanScheduleScopePlan
	RecordPlanScheduleScopeActivity                 = planningmodel.RecordPlanScheduleScopeActivity
	CrossProjectPlanScheduleDuration                = planningmodel.CrossProjectPlanScheduleDuration
	CrossProjectPlanScheduleChange                  = planningmodel.CrossProjectPlanScheduleChange
	CrossProjectPlanSchedulePlanPreview             = planningmodel.CrossProjectPlanSchedulePlanPreview
	CrossProjectPlanScheduleItem                    = planningmodel.CrossProjectPlanScheduleItem
	CrossProjectPlanSchedulePlanResult              = planningmodel.CrossProjectPlanSchedulePlanResult
	CrossProjectPlanDependency                      = planningmodel.CrossProjectPlanDependency
	CrossProjectPlanDateRule                        = planningmodel.CrossProjectPlanDateRule
	RecordPlanCrossProjectDateRulePresetBinding     = planningmodel.RecordPlanCrossProjectDateRulePresetBinding
)

const (
	NodeScheduleModeNodeTotal = planningmodel.NodeScheduleModeNodeTotal
	NodeScheduleModePerPerson = planningmodel.NodeScheduleModePerPerson
	NodeScheduleModeDynamic   = planningmodel.NodeScheduleModeDynamic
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
	ReadableSummaryNodes      func(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID string, nodes []planningmodel.WorkTimeNode) ([]bool, error)
	AuthorizeWrite            func(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID string) (validateCreateNode func(ctx context.Context, nodeID string) error, err error)
	LookupIdempotency         func(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, key string, digest [sha256.Size]byte) (response []byte, found bool, err error)
	SaveIdempotency           func(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, key string, digest [sha256.Size]byte, response any) error
	AppendWorkTimeEntryOutbox func(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID, projectID, recordID, entryID string, revision int64, eventType string) error
}

// ServiceOption configures optional planning domain collaborators.
type ServiceOption func(*Service)

// WithProjectEvents attaches the transaction-bound project event/outbox writer.
func WithProjectEvents(writer planningtx.ProjectEventWriter) ServiceOption {
	return func(s *Service) {
		s.projectEvents = writer
	}
}

// WithDateRuleBindingsCollaborators attaches read-only peer activity
// verification collaborators for cross-project date-rule bindings.
func WithDateRuleBindingsCollaborators(collaborators planningtx.DateRuleBindingsCollaborators) ServiceOption {
	return func(s *Service) {
		s.dateRuleBindings = collaborators
	}
}

// WithPersonalPlanCollaborators attaches read-only work-item, node-flow, and
// dynamic task projection collaborators for record node personal plans.
func WithPersonalPlanCollaborators(collaborators planningtx.PersonalPlanCollaborators) ServiceOption {
	return func(s *Service) {
		s.personalPlan = collaborators
	}
}

// WithWorkItemWriter attaches transaction-bound workitem domain contracts used
// by planning core commands (task template creation, plan activity revision
// updates, node flow reads, and link creation).
func WithWorkItemWriter(writer workitemtx.Writer) ServiceOption {
	return func(s *Service) {
		s.workItem = writer
	}
}

// WithAutomationWriter sets the transaction-bound plan date projection writer.
func WithAutomationWriter(writer automationtx.Writer) ServiceOption {
	return func(s *Service) { s.automationDates = writer }
}

// Service owns the planning bounded context's regional holiday calendars,
// tenant work calendars, planning teams, work-time entry ledgers, project
// cross-project date-rule bindings, work-item node personal plans, task
// templates, node task bindings, plan trees, dependencies, date rules, and
// plan baselines.
type Service struct {
	automationDates automationtx.Writer
	*HolidayCalendarService
	tx               *platformdb.TxManager
	workTime         WorkTimeCollaborators
	projectEvents    planningtx.ProjectEventWriter
	dateRuleBindings planningtx.DateRuleBindingsCollaborators
	personalPlan     planningtx.PersonalPlanCollaborators
	workItemMu       sync.RWMutex
	workItem         workitemtx.Writer
}

// BindWorkItemPipeline wires or updates the workitem transactional pipeline
// after composition breaks the workitem <-> planning initialization cycle.
func (s *Service) BindWorkItemPipeline(pipeline workitemtx.RecordPipeline) {
	if s == nil || pipeline == nil {
		return
	}
	s.workItemMu.Lock()
	s.workItem.RecordPipeline = pipeline
	s.workItemMu.Unlock()
}

// BindWorkItemWriter replaces the full workitem writer contract on s.
func (s *Service) BindWorkItemWriter(writer workitemtx.Writer) {
	if s == nil {
		return
	}
	s.workItemMu.Lock()
	s.workItem = writer
	s.workItemMu.Unlock()
}

func (s *Service) workItemWriter() workitemtx.Writer {
	s.workItemMu.RLock()
	writer := s.workItem
	s.workItemMu.RUnlock()
	return writer
}

// Writer returns the transaction-bound planningtx.Writer backed by s.
func (s *Service) Writer() planningtx.Writer {
	return planningtx.Writer{
		DateRuleBindings: s.DateRuleBindingsWriter(),
		PlanCore:         planCoreWriter{service: s},
	}
}

// NewService constructs a planning Service backed by tx and collaborators.
func NewService(tx *platformdb.TxManager, workTime WorkTimeCollaborators, opts ...ServiceOption) *Service {
	svc := &Service{
		HolidayCalendarService: NewHolidayCalendarService(tx, nil),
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

func actorMemberID(actor planningmodel.Actor) string {
	if actor.IsApplication() {
		return ""
	}
	return actor.MemberID()
}

func projectRoleAccessTx(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor, projectID string, lock bool) (int64, string, error) {
	return authzread.ProjectRoleAccess(ctx, tx, actor.Subject, projectID, lock)
}

func projectAccessWithRoleTx(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor, projectID string, write bool) (int64, string, error) {
	revision, role, err := projectRoleAccessTx(ctx, tx, actor, projectID, write)
	if err == nil && write && role == "viewer" {
		err = errs.Forbidden("project_read_only", "当前成员没有项目写权限")
	}
	return revision, role, err
}

func requireConfigAdminTx(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor, projectID string, write bool) (int64, error) {
	return authzread.RequireConfigAdmin(ctx, tx, actor.Subject, projectID, write)
}

func (s *Service) appendProjectEvent(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error {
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

func conflict(code, message string) error { return errs.Conflict(code, message) }

func forbidden(code, message string) error {
	return errs.Forbidden(code, message)
}

func invisibleRecord() error {
	return planningbiz.Missing("record_not_found", "工作项不存在或无法访问")
}

func recordActionForbidden() error {
	return forbidden("record_action_forbidden", "当前身份没有此工作项类型的操作权限")
}

func validSchedule(schedule *planningbiz.Schedule) bool {
	if schedule == nil {
		return true
	}
	if !planningbiz.ValidScheduleDate(schedule.StartDate) || !planningbiz.ValidScheduleDate(schedule.DueDate) {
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
	return planningmodel.ValidWorkItemID(id)
}

package planningcontract

import (
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"ones.local/backend/internal/platform/errs"
	platformid "ones.local/backend/internal/platform/id"
)

const (
	MaxRecordPlanDescendants = 500
	MaxRecordPlanDateRules   = 250
	MaxRecordPlanWorkdays    = 366

	TaskDependencyFinishToStart  = "finish_to_start"
	TaskDependencyFinishToFinish = "finish_to_finish"

	PlanDeliverableGateSatisfied = "satisfied"
	PlanDeliverableGatePending   = "pending"
	PlanDeliverableGateUnmet     = "unmet"
	PlanDeliverableGateTrimmed   = "trimmed"

	RecordTaskNodeChangedEvent           = "work_item.task_node_changed"
	MaxListedRecordNodeTasks             = 100
	RecordNodeTaskReadPermission         = "record_node_task.read"
	RecordTaskNodeBindingWritePermission = "record_node_task.change_binding"

	RecordPlanBaselineCreatedEvent = "work_item.plan_baseline_created"
	RecordPlanBaselineDeletedEvent = "work_item.plan_baseline_deleted"

	RecordWorkflowEpochForRecordSQL = `COALESCE((SELECT max(m.record_revision) FROM record_workflow_migrations m
	WHERE (m.tenant_id,m.project_id,m.record_id)=(r.tenant_id,r.project_id,r.id)),0)`

	// CurrentRecordTaskNodeScopeSQL matches the published parent flow and its
	// current workflow visit so migrating away and back cannot restore prior node bindings.
	CurrentRecordTaskNodeScopeSQL = `(binding.tenant_id,binding.project_id,binding.owner_id,binding.owner_flow_revision,binding.owner_flow_key,binding.owner_workflow_epoch)
	= (r.tenant_id,r.project_id,r.id,r.flow_config_revision,r.flow_key,` + RecordWorkflowEpochForRecordSQL + `)`

	PlanActivityPredecessorFlowSQL = `LEFT JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
		= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)`

	planActivityAuditAutomationCauseSQL = `COALESCE(audit.caused_by_automation_project_id, audit.project_id) AS project_id,
	COALESCE(audit.caused_by_automation_run_id, audit.actor_automation_run_id) AS run_id`
)

func planActivityAuditRecordScopeSQL(recordAlias string) string {
	return `(audit.tenant_id, audit.project_id, audit.resource_id) = (` + recordAlias + `.tenant_id, ` + recordAlias + `.project_id, ` + recordAlias + `.id::text)
		AND audit.resource_type = 'work_item' AND ` + recordAlias + `.archived_at IS NULL AND ` + recordAlias + `.deleted_at IS NULL`
}

// AutomationStatusOriginSelectSQL builds the read-only LATERAL subquery reading
// the current status entry's automation origin.
func AutomationStatusOriginSelectSQL(recordAlias, condition string) string {
	return `SELECT ` + planActivityAuditAutomationCauseSQL + `, 0 AS node_attempt
		FROM audit_events audit WHERE (` + condition + `) AND ` + planActivityAuditRecordScopeSQL(recordAlias) + `
		AND audit.event_type = 'work_item.status_changed' AND audit.resource_revision = ` + recordAlias + `.status_entered_revision
		AND audit.details->>'status' = ` + recordAlias + `.status
		ORDER BY audit.id LIMIT 1`
}

// PlanActivityAutomationOriginSQL builds the read-only LATERAL join attributing
// a completed activity predecessor's automation origin.
func PlanActivityAutomationOriginSQL(nodeID, collect string) string {
	return `LEFT JOIN LATERAL (
		(` + AutomationStatusOriginSelectSQL("r", collect+` AND (`+nodeID+`) = ''`) + `)
		UNION ALL
		(SELECT ` + planActivityAuditAutomationCauseSQL + `, attempt.attempt AS node_attempt
		FROM record_node_attempts attempt JOIN audit_events audit ON ` + planActivityAuditRecordScopeSQL("r") + `
		WHERE (` + collect + `) AND (` + nodeID + `) <> ''
		AND (attempt.tenant_id, attempt.project_id, attempt.record_id, attempt.current_node_id) = (r.tenant_id, r.project_id, r.id, (` + nodeID + `))
		AND attempt.snapshot->>'state' = 'completed' AND attempt.snapshot->>'archivedByWorkflowMigration' IS DISTINCT FROM 'true'
		AND audit.event_type = 'work_item.node_completed' AND audit.resource_revision <= r.revision
		AND audit.details->>'workflowId' = r.flow_key AND audit.details->>'nodeId' = attempt.node_id
		AND audit.details->'attempt' = to_jsonb(attempt.attempt)
		ORDER BY audit.resource_revision DESC, audit.id LIMIT 1)
	) origin ON true`
}

// PlanActivityDoneSQL returns the read-only SQL predicate checking whether a
// record or workflow node activity is currently completed.
func PlanActivityDoneSQL(nodeID string) string {
	return `CASE WHEN r.deleted_at IS NOT NULL THEN false WHEN (` + nodeID + `) <> '' THEN EXISTS (
		SELECT 1 FROM record_node_attempts a WHERE (a.tenant_id, a.project_id, a.record_id, a.current_node_id)
			= (r.tenant_id, r.project_id, r.id, (` + nodeID + `)) AND a.snapshot->>'state' = 'completed'
	) ELSE EXISTS (
		SELECT 1 FROM jsonb_array_elements(flow.snapshot->'statuses') AS status_definition
		WHERE status_definition->>'id' = r.status AND status_definition->>'category' = 'done'
	) END`
}

// PlanSettingsRevision is the complete administrator's settings version token.
type PlanSettingsRevision string

// Valid reports whether revision is a canonical lowercase SHA-256 hex digest.
func (revision PlanSettingsRevision) Valid() bool {
	return WorkItemRevision(revision).Valid()
}

// PlanActivityRevision binds a target activity and the dependency coordinates
// that the caller can currently read.
type PlanActivityRevision string

// Valid reports whether revision is a canonical lowercase SHA-256 hex digest.
func (revision PlanActivityRevision) Valid() bool {
	return WorkItemRevision(revision).Valid()
}

// RecordTaskNodeBindingRevision is an opaque precondition for changing one task's node assignment.
type RecordTaskNodeBindingRevision string

// Valid reports whether revision is a canonical lowercase SHA-256 hex digest.
func (revision RecordTaskNodeBindingRevision) Valid() bool {
	return WorkItemRevision(revision).Valid()
}

// PendingDateRuleRevision is the opaque revision token for pending cross-project date rules.
type PendingDateRuleRevision string

// Valid reports whether revision is a canonical base64url-encoded SHA-256 digest.
func (revision PendingDateRuleRevision) Valid() bool {
	encoding := base64.RawURLEncoding.Strict()
	if len(revision) != encoding.EncodedLen(sha256.Size) {
		return false
	}
	decoded, err := encoding.DecodeString(string(revision))
	return err == nil && len(decoded) == sha256.Size
}

// RecordPlanPendingDateRuleProof captures the persisted pending-rule state used
// to derive PendingDateRuleRevision.
type RecordPlanPendingDateRuleProof struct {
	Since                  time.Time
	InitialFlowRevision    int64
	InitialFlowKey         string
	InitialBindingRevision int64
	CurrentFlowRevision    int64
	CurrentFlowKey         string
	CurrentBindingRevision int64
}

// Revision computes the caller-scoped PendingDateRuleRevision token.
func (proof RecordPlanPendingDateRuleProof) Revision(tenantID, memberID, projectID, recordID string) PendingDateRuleRevision {
	facts := fmt.Sprintf("pending-record-plan-date-rules-v1\x00%s\x00%s\x00%s\x00%s\x00%d\x00%d\x00%s\x00%d\x00%d\x00%s\x00%d",
		tenantID, memberID, projectID, recordID, proof.Since.UnixMicro(),
		proof.InitialFlowRevision, proof.InitialFlowKey, proof.InitialBindingRevision,
		proof.CurrentFlowRevision, proof.CurrentFlowKey, proof.CurrentBindingRevision)
	digest := sha256.Sum256([]byte(facts))
	return PendingDateRuleRevision(base64.RawURLEncoding.EncodeToString(digest[:]))
}

// RecordPlanPendingDateRules is an administrator-only plan projection.
type RecordPlanPendingDateRules struct {
	Since       time.Time               `json:"since"`
	NeedsReview bool                    `json:"needsReview"`
	Revision    PendingDateRuleRevision `json:"revision"`
}

// RecordPlanRowID formats a work item / task plan row identifier.
func RecordPlanRowID(recordID string) string { return "record:" + recordID }

// PlanActivityEndpoint identifies a record or workflow-node activity in a plan.
type PlanActivityEndpoint struct {
	RecordID string
	NodeID   string
}

// ID returns the canonical activity identifier ("record:<id>" or "node:<id>:<nodeId>").
func (endpoint PlanActivityEndpoint) ID() string {
	if endpoint.NodeID != "" {
		return "node:" + endpoint.RecordID + ":" + endpoint.NodeID
	}
	return RecordPlanRowID(endpoint.RecordID)
}

// ParseActivityEndpoint parses an activity identifier into a PlanActivityEndpoint.
func ParseActivityEndpoint(id string) (PlanActivityEndpoint, bool) {
	recordID, nodeID, ok := ParsePlanActivityEndpoint(id)
	if !ok {
		return PlanActivityEndpoint{}, false
	}
	return PlanActivityEndpoint{RecordID: recordID, NodeID: nodeID}, true
}

// PlanActivityEdge identifies one activity dependency predecessor edge.
type PlanActivityEdge struct {
	Predecessor    PlanActivityEndpoint
	Kind           string
	ScheduleLinked *bool
}

// ProjectedPlanDependency represents a hypothetical add/remove dependency edge
// evaluated during draft DAG cycle checks.
type ProjectedPlanDependency struct {
	TargetRecord      string `json:"target_record"`
	TargetNode        string `json:"target_node"`
	PredecessorRecord string `json:"predecessor_record"`
	PredecessorNode   string `json:"predecessor_node"`
	Remove            bool   `json:"remove"`
}

// ScheduleLinkEnabled reports whether a dependency's schedule link flag is active (defaults to true).
func ScheduleLinkEnabled(value *bool) bool {
	return value == nil || *value
}

// CloneSchedule returns a deep copy of schedule, or nil if schedule is nil.
func CloneSchedule(s *Schedule) *Schedule {
	if s == nil {
		return nil
	}
	copied := *s
	if s.EstimateMinutes != nil {
		m := *s.EstimateMinutes
		copied.EstimateMinutes = &m
	}
	return &copied
}

// TaskDependency describes a task-to-task dependency edge.
type TaskDependency struct {
	PredecessorID  string `json:"predecessorId"`
	Kind           string `json:"kind"`
	ScheduleLinked *bool  `json:"scheduleLinked,omitempty"`
}

// UpdateRecordPlanTaskDependenciesInput patches a task's task-level dependencies.
type UpdateRecordPlanTaskDependenciesInput struct {
	Revision PlanActivityRevision `json:"revision"`
	Set      []TaskDependency     `json:"set,omitempty"`
	Remove   []string             `json:"remove,omitempty"`
}

// RecordPlanTaskDependencyResult reports the updated task and activity revision.
type RecordPlanTaskDependencyResult struct {
	TaskID           string               `json:"taskId"`
	Revision         int64                `json:"-"`
	ActivityRevision PlanActivityRevision `json:"revision"`
}

// PlanActivityDependency describes a plan-level activity dependency edge.
type PlanActivityDependency struct {
	PredecessorID  string `json:"predecessorId"`
	Kind           string `json:"kind"`
	ScheduleLinked *bool  `json:"scheduleLinked,omitempty"`
}

// UpdateRecordPlanActivityDependenciesInput patches an activity's dependencies.
type UpdateRecordPlanActivityDependenciesInput struct {
	Revision PlanActivityRevision     `json:"revision"`
	TargetID string                   `json:"targetId"`
	Set      []PlanActivityDependency `json:"set,omitempty"`
	Remove   []string                 `json:"remove,omitempty"`
}

// RecordPlanActivityDependencyResult reports the updated activity dependency revision.
type RecordPlanActivityDependencyResult struct {
	RecordID         string               `json:"recordId"`
	Revision         int64                `json:"-"`
	ActivityRevision PlanActivityRevision `json:"revision"`
}

// RecordPlanActivityRevisionResult returns the current caller-scoped revision of an activity.
type RecordPlanActivityRevisionResult struct {
	ActivityID string               `json:"activityId"`
	Revision   PlanActivityRevision `json:"revision"`
}

// RecordPlanNodeSchedule pairs a workflow node ID with its planned schedule.
type RecordPlanNodeSchedule struct {
	NodeID   string   `json:"nodeId"`
	Schedule Schedule `json:"schedule"`
}

// RecordPlanMilestone represents a user-authored milestone on a work-item plan.
type RecordPlanMilestone struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Date  string `json:"date"`
}

// RecordPlanDateRule describes a relative workday date rule between two plan activities.
type RecordPlanDateRule struct {
	SourceRowID    string `json:"sourceRowId"`
	SourceDate     string `json:"sourceDate"`
	TargetRowID    string `json:"targetRowId"`
	TargetDate     string `json:"targetDate"`
	OffsetWorkdays int    `json:"offsetWorkdays"`
}

// UpdateRecordPlanDateRulesInput updates a plan's explicit date rules override.
type UpdateRecordPlanDateRulesInput struct {
	RecordRevision WorkItemRevision      `json:"recordRevision"`
	Revision       PlanSettingsRevision  `json:"revision"`
	Rules          *[]RecordPlanDateRule `json:"rules"`
}

// UpdateRecordPlanDateRulesResult reports the updated plan settings revision.
type UpdateRecordPlanDateRulesResult struct {
	Revision         int64                `json:"-"`
	SettingsRevision PlanSettingsRevision `json:"revision"`
}

// RecordPlanSettings carries persisted node schedules, milestones, and optional
// date-rule overrides for one root work item's plan.
type RecordPlanSettings struct {
	Revision         int64                           `json:"-"`
	RevisionToken    PlanSettingsRevision            `json:"revision,omitempty"`
	NodeSchedules    []RecordPlanNodeSchedule        `json:"nodeSchedules"`
	Milestones       []RecordPlanMilestone           `json:"milestones"`
	DateRules        *[]RecordPlanDateRule           `json:"-"`
	PendingDateRules *RecordPlanPendingDateRuleProof `json:"-"`
}

// RecordPlanSettingsView carries the visible schedule projection. Only a caller
// admitted to replace it receives FullRevision.
type RecordPlanSettingsView struct {
	RecordPlanSettings
	FullRevision *PlanSettingsRevision `json:"revision,omitempty"`
}

// UpdateRecordPlanInput replaces a work item's complete plan settings.
type UpdateRecordPlanInput struct {
	RecordRevision   WorkItemRevision     `json:"recordRevision"`
	SettingsRevision PlanSettingsRevision `json:"revision"`
	RecordPlanSettings
}

// RecordPlanPlannedDuration carries an optional explicit planned duration override.
type RecordPlanPlannedDuration struct {
	Workdays *int `json:"workdays,omitempty"`
}

// RecordPlanAppliedDuration captures the prior planned duration for undo receipts.
type RecordPlanAppliedDuration struct {
	Before *int `json:"before"`
}

// EqualRecordPlanDuration reports whether two optional workday durations are equal.
func EqualRecordPlanDuration(a, b *int) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// RecordPlanOptions controls optional projections when reading a work item plan.
type RecordPlanOptions struct {
	CriticalPath bool
	BaselineID   string
}

// RecordPlanRowCriticalPath summarizes critical-path metrics for one plan row.
type RecordPlanRowCriticalPath struct {
	TotalFloatWorkdays *int `json:"totalFloatWorkdays,omitempty"`
	Critical           bool `json:"critical"`
	Skipped            bool `json:"skipped,omitempty"`
}

// RecordPlanCriticalEdge identifies one tight dependency edge on the critical path.
type RecordPlanCriticalEdge struct {
	PredecessorID string `json:"predecessorId"`
	SuccessorID   string `json:"successorId"`
	Kind          string `json:"kind"`
}

// RecordPlanCriticalPath summarizes critical-path computation results for a plan.
type RecordPlanCriticalPath struct {
	ProjectEndDate   string                   `json:"projectEndDate,omitempty"`
	CriticalRowCount int                      `json:"criticalRowCount"`
	CriticalEdges    []RecordPlanCriticalEdge `json:"criticalEdges"`
	Partial          bool                     `json:"partial,omitempty"`
}

// RecordPlanDeliverableConclusion summarizes the overall conclusion of a generated deliverable.
type RecordPlanDeliverableConclusion struct {
	NodeID     string `json:"nodeId"`
	NodeName   string `json:"nodeName"`
	OptionID   string `json:"optionId"`
	OptionName string `json:"optionName"`
	Outcome    string `json:"outcome"`
	Blocked    bool   `json:"blocked,omitempty"`
}

// RecordPlanGeneratedDeliverable projects one generated deliverable attached to a plan row.
type RecordPlanGeneratedDeliverable struct {
	BindingID            string                           `json:"bindingId"`
	SourceConfigRevision int64                            `json:"sourceConfigRevision"`
	RecordID             string                           `json:"recordId"`
	TypeID               string                           `json:"typeId"`
	Title                string                           `json:"title"`
	Status               string                           `json:"status"`
	StatusName           string                           `json:"statusName,omitempty"`
	StatusCategory       string                           `json:"statusCategory,omitempty"`
	RequireCompletion    bool                             `json:"requireCompletion,omitempty"`
	ElementKey           string                           `json:"elementKey,omitempty"`
	RequireConclusion    string                           `json:"requireConclusion,omitempty"`
	ConclusionNodeID     string                           `json:"conclusionNodeId,omitempty"`
	GateState            string                           `json:"gateState,omitempty"`
	Archived             bool                             `json:"archived,omitempty"`
	Conclusion           *RecordPlanDeliverableConclusion `json:"conclusion,omitempty"`
}

// RecordNodeTask represents one visible task bound to a parent workflow node.
type RecordNodeTask struct {
	ID              string                        `json:"id"`
	Title           string                        `json:"title"`
	TypeID          string                        `json:"typeId"`
	Status          string                        `json:"status"`
	BindingRevision RecordTaskNodeBindingRevision `json:"bindingRevision"`
	AssigneeIDs     []string                      `json:"assigneeIds,omitempty"`
	Schedule        *Schedule                     `json:"schedule,omitempty"`
	CanMove         bool                          `json:"canMove,omitempty"`
}

// RecordNodeTasks lists the visible tasks bound to a parent workflow node.
type RecordNodeTasks struct {
	Items     []RecordNodeTask `json:"items"`
	Truncated bool             `json:"truncated,omitempty"`
	CanManage bool             `json:"canManage"`
}

// SetRecordTaskNodeInput rebinds or detaches one task's owning workflow node.
type SetRecordTaskNodeInput struct {
	BindingRevision RecordTaskNodeBindingRevision `json:"bindingRevision"`
	NodeID          string                        `json:"nodeId"`
}

// RecordTaskNodeBinding describes a task's current workflow node binding and revision token.
type RecordTaskNodeBinding struct {
	TaskID          string                        `json:"taskId"`
	NodeID          string                        `json:"nodeId,omitempty"`
	BindingRevision RecordTaskNodeBindingRevision `json:"bindingRevision"`
}

// TaskTemplateScheduleInput requests a forward/backward schedule preview for a task template.
type TaskTemplateScheduleInput struct {
	AnchorDate        string `json:"anchorDate"`
	ScheduleDirection string `json:"scheduleDirection"`
}

// TaskTemplateScheduleItem carries the scheduled dates for one template task item.
type TaskTemplateScheduleItem struct {
	ItemID      string   `json:"itemId"`
	Title       string   `json:"title"`
	OwnerNodeID string   `json:"ownerNodeId,omitempty"`
	Schedule    Schedule `json:"schedule"`
}

// TaskTemplateSchedulePreview returns the calculated task template schedule and revisions.
type TaskTemplateSchedulePreview struct {
	ConfigRevision   int64                      `json:"configRevision"`
	CalendarRevision int64                      `json:"calendarRevision"`
	Items            []TaskTemplateScheduleItem `json:"items"`
}

// TaskTemplateOwnerNodeWorkflow pins the parent workflow identity/visit when a
// task template targets parent workflow nodes or schedule rules.
type TaskTemplateOwnerNodeWorkflow struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	Epoch    int64  `json:"epoch"`
}

// TaskTemplateItemAssignments carries per-item assignee and role assignment overrides.
type TaskTemplateItemAssignments struct {
	AssigneeIDs     *[]string           `json:"assigneeIds,omitempty"`
	RoleAssignments map[string][]string `json:"roleAssignments,omitempty"`
}

// CreateTaskTemplateApplyInput carries the normalized task-template application parameters.
type CreateTaskTemplateApplyInput struct {
	AnchorDate                            string                                 `json:"anchorDate,omitempty"`
	ScheduleDirection                     string                                 `json:"scheduleDirection,omitempty"`
	ExpectedCalendarRevision              *int64                                 `json:"expectedCalendarRevision,omitempty"`
	AssigneeIDs                           []string                               `json:"assigneeIds,omitempty"`
	ExpectedConfigRevision                *int64                                 `json:"expectedConfigRevision,omitempty"`
	ExpectedRoleDefaultsRevision          *int64                                 `json:"expectedRoleDefaultsRevision,omitempty"`
	ExpectedBusinessLineDirectoryRevision *int64                                 `json:"expectedBusinessLineDirectoryRevision,omitempty"`
	ItemAssignments                       map[string]TaskTemplateItemAssignments `json:"itemAssignments,omitempty"`
	ItemValues                            map[string]map[string]json.RawMessage  `json:"itemValues,omitempty"`
}

// RecordPlanBaselineSummary carries the metadata of one saved plan baseline.
type RecordPlanBaselineSummary struct {
	ID                string    `json:"id"`
	RecordID          string    `json:"recordId"`
	Name              string    `json:"name"`
	Description       string    `json:"description,omitempty"`
	RecordRevision    int64     `json:"-"`
	CreatedAt         time.Time `json:"createdAt"`
	CreatedByMemberID string    `json:"createdByMemberId,omitempty"`
	UpdatedAt         time.Time `json:"updatedAt"`
}

// RecordPlanBaselineList lists baselines and capabilities for one work item plan.
type RecordPlanBaselineList struct {
	Enabled bool                        `json:"enabled"`
	CanEdit bool                        `json:"canEdit"`
	Items   []RecordPlanBaselineSummary `json:"items"`
}

// RecordPlanBaselineRow projects one captured row inside a saved plan baseline.
type RecordPlanBaselineRow struct {
	ID                      string                   `json:"id"`
	Kind                    string                   `json:"kind"`
	ParentID                string                   `json:"parentId,omitempty"`
	RecordID                string                   `json:"recordId"`
	NodeID                  string                   `json:"nodeId,omitempty"`
	MilestoneID             string                   `json:"milestoneId,omitempty"`
	IsMilestone             bool                     `json:"isMilestone,omitempty"`
	Title                   string                   `json:"title"`
	Schedule                *Schedule                `json:"schedule,omitempty"`
	PlannedDurationWorkdays *int                     `json:"plannedDurationWorkdays,omitempty"`
	AssigneeIDs             []string                 `json:"assigneeIds,omitempty"`
	PredecessorIDs          []string                 `json:"predecessorIds,omitempty"`
	TaskDependencies        []TaskDependency         `json:"taskDependencies,omitempty"`
	ActivityDependencies    []PlanActivityDependency `json:"activityDependencies,omitempty"`
}

// RecordPlanBaseline returns a single saved plan baseline with caller-visible rows.
type RecordPlanBaseline struct {
	RecordPlanBaselineSummary
	Rows    []RecordPlanBaselineRow `json:"rows"`
	Partial bool                    `json:"partial,omitempty"`
}

// CreateRecordPlanBaselineInput creates one saved plan baseline snapshot.
type CreateRecordPlanBaselineInput struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// UpdateRecordPlanBaselineInput renames or edits the description of one baseline.
type UpdateRecordPlanBaselineInput struct {
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
}

// BatchCreateRecordPlanBaselinesInput creates baselines across up to 50 work items.
type BatchCreateRecordPlanBaselinesInput struct {
	RecordIDs   []string `json:"recordIds"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
}

// BatchCreateRecordPlanBaselineItem reports one per-record outcome in a batch create.
type BatchCreateRecordPlanBaselineItem struct {
	RecordID     string                     `json:"recordId"`
	Baseline     *RecordPlanBaselineSummary `json:"baseline,omitempty"`
	ErrorCode    string                     `json:"errorCode,omitempty"`
	ErrorMessage string                     `json:"errorMessage,omitempty"`
}

// BatchCreateRecordPlanBaselinesResult aggregates outcomes from batch baseline creation.
type BatchCreateRecordPlanBaselinesResult struct {
	Items []BatchCreateRecordPlanBaselineItem `json:"items"`
}

// CompareRecordPlanBaselinesInput compares a baseline against another baseline or the live plan.
type CompareRecordPlanBaselinesInput struct {
	BaselineID          string   `json:"baselineId"`
	TargetBaselineID    string   `json:"targetBaselineId,omitempty"`
	ChangedOnly         bool     `json:"changedOnly,omitempty"`
	MinVarianceWorkdays *int     `json:"minVarianceWorkdays,omitempty"`
	RowKinds            []string `json:"rowKinds,omitempty"`
}

// RecordPlanBaselineCompareRow carries variance metrics for one plan row comparison.
type RecordPlanBaselineCompareRow struct {
	ID                       string    `json:"id"`
	Kind                     string    `json:"kind"`
	ParentID                 string    `json:"parentId,omitempty"`
	RecordID                 string    `json:"recordId"`
	NodeID                   string    `json:"nodeId,omitempty"`
	MilestoneID              string    `json:"milestoneId,omitempty"`
	IsMilestone              bool      `json:"isMilestone,omitempty"`
	Title                    string    `json:"title"`
	Status                   string    `json:"status"`
	BaseSchedule             *Schedule `json:"baseSchedule,omitempty"`
	TargetSchedule           *Schedule `json:"targetSchedule,omitempty"`
	BaseDurationWorkdays     *int      `json:"baseDurationWorkdays,omitempty"`
	TargetDurationWorkdays   *int      `json:"targetDurationWorkdays,omitempty"`
	StartVarianceWorkdays    *int      `json:"startVarianceWorkdays,omitempty"`
	DueVarianceWorkdays      *int      `json:"dueVarianceWorkdays,omitempty"`
	DurationVarianceWorkdays *int      `json:"durationVarianceWorkdays,omitempty"`
	EstimateMinutesDelta     *int      `json:"estimateMinutesDelta,omitempty"`
	AssigneesChanged         bool      `json:"assigneesChanged"`
	BaseAssigneeIDs          []string  `json:"baseAssigneeIds,omitempty"`
	TargetAssigneeIDs        []string  `json:"targetAssigneeIds,omitempty"`
}

// RecordPlanBaselineCompareSummary aggregates variance counts and project end date delta.
type RecordPlanBaselineCompareSummary struct {
	DelayedRowCount            int    `json:"delayedRowCount"`
	AheadRowCount              int    `json:"aheadRowCount"`
	AddedRowCount              int    `json:"addedRowCount"`
	RemovedRowCount            int    `json:"removedRowCount"`
	ChangedRowCount            int    `json:"changedRowCount"`
	UnchangedRowCount          int    `json:"unchangedRowCount"`
	BaseProjectEndDate         string `json:"baseProjectEndDate,omitempty"`
	TargetProjectEndDate       string `json:"targetProjectEndDate,omitempty"`
	ProjectEndVarianceWorkdays *int   `json:"projectEndVarianceWorkdays,omitempty"`
}

// RecordPlanBaselineCompareResult returns baseline comparison summary and rows.
type RecordPlanBaselineCompareResult struct {
	BaseBaseline   RecordPlanBaselineSummary        `json:"baseBaseline"`
	TargetBaseline *RecordPlanBaselineSummary       `json:"targetBaseline,omitempty"`
	Summary        RecordPlanBaselineCompareSummary `json:"summary"`
	Rows           []RecordPlanBaselineCompareRow   `json:"rows"`
	Partial        bool                             `json:"partial,omitempty"`
}

// ValidRecordPlanRuleDate reports whether date is "start" or "finish".
func ValidRecordPlanRuleDate(date string) bool {
	return date == "start" || date == "finish"
}

// CompareRecordPlanRuleEndpoints defines the canonical ordering of plan date rules.
func CompareRecordPlanRuleEndpoints(a, b RecordPlanDateRule) int {
	return cmp.Or(cmp.Compare(a.SourceRowID, b.SourceRowID), cmp.Compare(a.TargetRowID, b.TargetRowID),
		cmp.Compare(a.SourceDate, b.SourceDate), cmp.Compare(a.TargetDate, b.TargetDate))
}

// NormalizeRecordPlanDateRules validates and sorts an explicit date-rule override list.
func NormalizeRecordPlanDateRules(input *[]RecordPlanDateRule) (*[]RecordPlanDateRule, error) {
	if input == nil {
		return nil, nil
	}
	if len(*input) > MaxRecordPlanDateRules {
		return nil, errs.Invalid("invalid_record_plan_date_rules", "计划表最多配置 250 条日期规则")
	}
	rules := append([]RecordPlanDateRule{}, (*input)...)
	slices.SortFunc(rules, CompareRecordPlanRuleEndpoints)
	for i, rule := range rules {
		_, sourceValid := ParseActivityEndpoint(rule.SourceRowID)
		_, targetValid := ParseActivityEndpoint(rule.TargetRowID)
		if !sourceValid || !targetValid || rule.SourceRowID == rule.TargetRowID ||
			!ValidRecordPlanRuleDate(rule.SourceDate) || !ValidRecordPlanRuleDate(rule.TargetDate) ||
			rule.OffsetWorkdays < -MaxRecordPlanWorkdays || rule.OffsetWorkdays > MaxRecordPlanWorkdays ||
			(i > 0 && CompareRecordPlanRuleEndpoints(rules[i-1], rule) == 0) {
			return nil, errs.Invalid("invalid_record_plan_date_rules", "日期规则须使用不同的有效活动、唯一的日期端点及 −366 至 366 个工作日的偏移")
		}
	}
	return &rules, nil
}

// InvalidRecordPlanMilestoneDateRule returns the canonical error for milestone start-date rules.
func InvalidRecordPlanMilestoneDateRule() error {
	return errs.Invalid("invalid_record_milestone_date_rule", "里程碑的日期规则须引用截止日")
}

// NormalizeRecordPlanSettings validates and normalizes node schedules and milestones.
func NormalizeRecordPlanSettings(input RecordPlanSettings) (RecordPlanSettings, error) {
	if len(input.NodeSchedules) > 50 || len(input.Milestones) > 100 {
		return RecordPlanSettings{}, errs.Invalid("invalid_record_plan", "计划表最多支持 50 项节点排期和 100 个里程碑")
	}
	input.NodeSchedules = append([]RecordPlanNodeSchedule{}, input.NodeSchedules...)
	input.Milestones = append([]RecordPlanMilestone{}, input.Milestones...)
	slices.SortFunc(input.NodeSchedules, func(a, b RecordPlanNodeSchedule) int { return cmp.Compare(a.NodeID, b.NodeID) })
	for i, node := range input.NodeSchedules {
		if !configIdentifier.MatchString(node.NodeID) || (i > 0 && input.NodeSchedules[i-1].NodeID == node.NodeID) {
			return RecordPlanSettings{}, errs.Invalid("invalid_record_plan_node", "每个有效流程节点只能设置一项排期")
		}
		schedule, err := NormalizeSchedule(&node.Schedule)
		if err != nil {
			return RecordPlanSettings{}, err
		}
		if schedule == nil {
			return RecordPlanSettings{}, errs.Invalid("invalid_record_plan_node", "节点排期须填写日期或预计工时")
		}
	}
	milestoneIDs := make(map[string]struct{}, len(input.Milestones))
	for i := range input.Milestones {
		milestone := &input.Milestones[i]
		_, duplicate := milestoneIDs[milestone.ID]
		if !configIdentifier.MatchString(milestone.ID) || duplicate || milestone.Date == "" || !ValidScheduleDate(milestone.Date) {
			return RecordPlanSettings{}, errs.Invalid("invalid_record_plan_milestone", "里程碑须有唯一有效的标识和计划日期")
		}
		title, err := normalizePlanTitle(milestone.Title)
		if err != nil {
			return RecordPlanSettings{}, err
		}
		milestone.Title = title
		milestoneIDs[milestone.ID] = struct{}{}
	}
	return input, nil
}

func normalizePlanTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if n := utf8.RuneCountInString(title); n < 1 || n > 200 || strings.ContainsRune(title, 0) {
		return "", errs.Invalid("invalid_title", "标题应为 1 至 200 个字符")
	}
	return title, nil
}

// ValidateTaskTemplateScheduleOptions validates anchor date, schedule direction, and optional calendar revision.
func ValidateTaskTemplateScheduleOptions(date, direction string, revision *int64) error {
	if !ValidScheduleDate(date) {
		return errs.Invalid("invalid_schedule_date", "排期日期须为有效的 YYYY-MM-DD 日期")
	}
	switch direction {
	case "":
		if revision != nil {
			return errs.Invalid("invalid_task_template_schedule", "指定日历修订号时须选择自动排期方向")
		}
	case "forward", "backward":
		if date == "" {
			return errs.Invalid("invalid_task_template_schedule", "自动排期须指定基准日期")
		}
	default:
		return errs.Invalid("invalid_task_template_schedule", "自动排期方向须为正排或倒排")
	}
	if revision != nil && *revision < 0 {
		return errs.Invalid("invalid_revision", "预期工作日日历修订号须为非负整数")
	}
	return nil
}

// ValidWorkItemID reports whether value is a canonical UUIDv7 work item identifier.
func ValidWorkItemID(value string) bool {
	return platformid.IsValidUUIDv7(value)
}

// ValidPlanActivityID reports whether value is a valid record:<uuidv7> or node:<uuidv7>:<nodeId> activity ID.
func ValidPlanActivityID(value string) bool {
	_, _, ok := ParsePlanActivityEndpoint(value)
	return ok
}

// RecordPlanDateRuleCycle checks whether a directed edge list contains any cycle.
func RecordPlanDateRuleCycle(edges [][2]string) bool {
	incoming := make(map[string]int)
	successors := make(map[string][]string)
	for _, edge := range edges {
		incoming[edge[0]] += 0
		incoming[edge[1]]++
		successors[edge[0]] = append(successors[edge[0]], edge[1])
	}
	queue := make([]string, 0, len(incoming))
	for id, count := range incoming {
		if count == 0 {
			queue = append(queue, id)
		}
	}
	for i := 0; i < len(queue); i++ {
		for _, next := range successors[queue[i]] {
			incoming[next]--
			if incoming[next] == 0 {
				queue = append(queue, next)
			}
		}
	}
	return len(queue) != len(incoming)
}

// FindTaskTemplateWorkday walks forward (step=1) or backward (step=-1) until
// count working days are observed according to isWorking.
func FindTaskTemplateWorkday(isWorking func(time.Time) bool, done func() error, date time.Time, step, count int) (time.Time, error) {
	for date.Year() > 0 && date.Year() <= 9999 {
		if done != nil {
			if err := done(); err != nil {
				return time.Time{}, err
			}
		}
		if isWorking(date) {
			count--
			if count == 0 {
				return date, nil
			}
		}
		date = date.AddDate(0, 0, step)
	}
	return time.Time{}, errs.Invalid("task_template_schedule_out_of_range", "在支持的日期范围内找不到足够的工作日")
}

// RecordNodeTaskNotFound returns the canonical missing error for a record workflow node task lookup.
func RecordNodeTaskNotFound() error {
	return &errs.Error{Status: 404, Code: "record_node_task_not_found", Message: "当前流程节点不存在或无法访问"}
}

// TaskTemplateNotFound returns the canonical missing error for a task template lookup.
func TaskTemplateNotFound() error {
	return &errs.Error{Status: 404, Code: "task_template_not_found", Message: "任务模板不存在或无法访问"}
}

// NormalizeTaskTemplateItemAssignments validates and normalizes per-item assignee and role overrides.
func NormalizeTaskTemplateItemAssignments(input map[string]TaskTemplateItemAssignments) (map[string]TaskTemplateItemAssignments, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > 50 {
		return nil, errs.Invalid("invalid_task_template_item_assignments", "最多可配置 50 个模板子任务指派")
	}
	normalized := make(map[string]TaskTemplateItemAssignments, len(input))
	for id, entry := range input {
		if !configIdentifier.MatchString(id) {
			return nil, errs.Invalid("invalid_task_template_item_assignments", "模板子任务标识无效")
		}
		var out TaskTemplateItemAssignments
		if entry.AssigneeIDs != nil {
			members := normalizeUniquePlanMemberIDs(*entry.AssigneeIDs)
			if len(members) > 50 {
				return nil, errs.Invalid("invalid_assignees", "单个工作项最多指定 50 名负责人")
			}
			out.AssigneeIDs = &members
		}
		if len(entry.RoleAssignments) > 0 {
			if len(entry.RoleAssignments) > 20 {
				return nil, errs.Invalid("invalid_role_assignments", "工作项角色成员配置无效")
			}
			roles := make(map[string][]string, len(entry.RoleAssignments))
			for roleID, members := range entry.RoleAssignments {
				if !configIdentifier.MatchString(roleID) {
					return nil, errs.Invalid("invalid_role_assignments", "工作项角色标识无效")
				}
				unique := normalizeUniquePlanMemberIDs(members)
				if len(unique) > 50 {
					return nil, errs.Invalid("invalid_role_assignments", "每个角色最多指定 50 名成员")
				}
				roles[roleID] = unique
			}
			out.RoleAssignments = roles
		}
		if out.AssigneeIDs != nil || len(out.RoleAssignments) > 0 {
			normalized[id] = out
		}
	}
	if len(normalized) == 0 {
		return nil, nil
	}
	return normalized, nil
}

func normalizeUniquePlanMemberIDs(ids []string) []string {
	result := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		result = append(result, trimmed)
	}
	return result
}

// TaskTemplateRequestDigest hashes the normalized apply-task-template request for idempotency checks.
func TaskTemplateRequestDigest(input CreateTaskTemplateApplyInput) ([32]byte, error) {
	payload, err := json.Marshal(struct {
		AnchorDate        string                                 `json:"anchorDate,omitempty"`
		ScheduleDirection string                                 `json:"scheduleDirection,omitempty"`
		AssigneeIDs       []string                               `json:"assigneeIds,omitempty"`
		ItemAssignments   map[string]TaskTemplateItemAssignments `json:"itemAssignments,omitempty"`
		ItemValues        map[string]map[string]json.RawMessage  `json:"itemValues,omitempty"`
	}{
		AnchorDate:        input.AnchorDate,
		ScheduleDirection: input.ScheduleDirection,
		AssigneeIDs:       input.AssigneeIDs,
		ItemAssignments:   input.ItemAssignments,
		ItemValues:        input.ItemValues,
	})
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(payload), nil
}

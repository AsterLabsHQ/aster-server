package planningkit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"ones.local/backend/internal/platform/errs"
)

const (
	MaxRecordPlanScheduleRows              = 551
	MaxProjectCrossProjectDateRulePeers    = 16
	ProjectCrossProjectDateRuleLocalToPeer = "local_to_peer"
	MaxGeneratedPlanDeliverables           = 200
	PlanDeliverableConclusionUnmetCode     = "plan_deliverable_conclusion_unmet"
	InvalidCrossProjectPlanDateRuleCode    = "invalid_cross_project_plan_date_rule"
	InvalidCrossProjectDateRulePresetCode  = "invalid_cross_project_date_rule_preset_bindings"
	CrossProjectPlanDateRuleUpdatedEvent   = "work_item.cross_project_plan_date_rule_updated"
	RecordPlanDraftPublishedEvent          = "work_item.plan_published"
	CrossProjectPlanDependencyUpdatedEvent = "work_item.cross_project_plan_dependency_updated"
	ApplyPendingRecordPlanDateRulesPerm    = "record_plan.apply_pending_date_rules"
)

// PlanDeliverableIncomplete returns the conflict error when a required
// deliverable is not completed.
func PlanDeliverableIncomplete() error {
	return errs.Conflict("plan_deliverable_incomplete", "请先完成要求的交付物")
}

// PlanDeliverableConclusionUnmet returns the conflict error when a required
// deliverable conclusion has not been satisfied.
func PlanDeliverableConclusionUnmet() error {
	return errs.Conflict(PlanDeliverableConclusionUnmetCode, "要求的交付物尚未给出符合要求的结论")
}

// MissingCrossProjectPlanDateRule returns the not-found error for unavailable
// cross-project date-rule endpoints.
func MissingCrossProjectPlanDateRule() error {
	return errs.NotFound("cross_project_plan_date_rule_not_found", "跨项目日期规则的计划活动不存在或无法访问")
}

// RecordPlanDraftRevision is a compare token for the caller's current draft
// projection. Internal publication and audit sequencing uses the database revision.
type RecordPlanDraftRevision string

// Valid reports whether revision is a lowercase 32-byte hex SHA-256 digest.
func (revision RecordPlanDraftRevision) Valid() bool {
	text := string(revision)
	decoded, err := hex.DecodeString(text)
	return err == nil && len(decoded) == sha256.Size && hex.EncodeToString(decoded) == text
}

// RecordPlanDraftDates holds staged start/due date edits in a shared plan draft.
type RecordPlanDraftDates struct {
	StartDate string `json:"startDate,omitempty"`
	DueDate   string `json:"dueDate,omitempty"`
}

// RecordPlanDraftEstimate holds a staged estimate edit in a shared plan draft.
type RecordPlanDraftEstimate struct {
	Minutes *int `json:"minutes,omitempty"`
}

// RecordPlanScheduleChange carries a single-activity requested date or duration change.
type RecordPlanScheduleChange struct {
	RowID                  string                     `json:"rowId"`
	Date                   string                     `json:"date,omitempty"`
	Workdays               *int                       `json:"workdays,omitempty"`
	PlannedDuration        *RecordPlanPlannedDuration `json:"plannedDuration,omitempty"`
	KeepRowIDs             []string                   `json:"keepRowIds,omitempty"`
	Schedule               *Schedule                  `json:"schedule,omitempty"`
	ExpectedRecordRevision *int64                     `json:"expectedRecordRevision,omitempty"`
	ExpectedPlanRevision   *int64                     `json:"expectedPlanRevision,omitempty"`
}

// RecordPlanScheduleDuration sets an explicit workday duration for one row.
type RecordPlanScheduleDuration struct {
	RowID    string `json:"rowId"`
	Workdays int    `json:"workdays"`
}

// RecordPlanScheduleInput carries a single-project schedule calculation request.
type RecordPlanScheduleInput struct {
	AnchorDate      string                       `json:"anchorDate,omitempty"`
	Direction       string                       `json:"direction"`
	Durations       []RecordPlanScheduleDuration `json:"durations,omitempty"`
	FixedRowIDs     []string                     `json:"fixedRowIds,omitempty"`
	Change          *RecordPlanScheduleChange    `json:"change,omitempty"`
	ContainNodeID   string                       `json:"containNodeId,omitempty"`
	MilestoneNodeID string                       `json:"milestoneNodeId,omitempty"`
}

// RecordPlanScheduleItem describes one calculated row change in a schedule preview.
type RecordPlanScheduleItem struct {
	RowID                   string    `json:"rowId"`
	Title                   string    `json:"title"`
	Kind                    string    `json:"kind"`
	IsMilestone             bool      `json:"isMilestone,omitempty"`
	Current                 *Schedule `json:"current,omitempty"`
	Schedule                Schedule  `json:"schedule"`
	Workdays                int       `json:"workdays,omitempty"`
	BaseDurationWorkdays    *int      `json:"baseDurationWorkdays,omitempty"`
	PlannedDurationWorkdays *int      `json:"plannedDurationWorkdays,omitempty"`
	PlannedDurationChanged  bool      `json:"plannedDurationChanged,omitempty"`
	Fixed                   bool      `json:"fixed"`
	Changed                 bool      `json:"changed"`
	Reason                  string    `json:"reason,omitempty"`
	RelatedRowIDs           []string  `json:"relatedRowIds,omitempty"`
	MilestonePhase          string    `json:"milestonePhase,omitempty"`
}

// RecordPlanSchedulePreview reports the previewed single-project schedule result.
type RecordPlanSchedulePreview struct {
	PreviewHash      string                   `json:"previewHash"`
	Items            []RecordPlanScheduleItem `json:"items"`
	CalendarRevision int64                    `json:"calendarRevision"`
	RecordRevision   int64                    `json:"recordRevision"`
	PlanRevision     int64                    `json:"planRevision"`
}

// RecordPlanScheduleApplyResult reports the applied single-project schedule result.
type RecordPlanScheduleApplyResult struct {
	ApplicationID    string `json:"applicationId,omitempty"`
	CalendarRevision int64  `json:"calendarRevision"`
	RecordRevision   int64  `json:"recordRevision"`
	PlanRevision     int64  `json:"planRevision"`
	ChangedCount     int    `json:"changedCount"`
}

// CrossProjectPlanDependency represents a persisted dependency between plan
// activities in two distinct projects.
type CrossProjectPlanDependency struct {
	ID             string                   `json:"id"`
	Target         CrossProjectPlanEndpoint `json:"target"`
	Predecessor    CrossProjectPlanEndpoint `json:"predecessor"`
	Kind           string                   `json:"kind"`
	ScheduleLinked bool                     `json:"scheduleLinked"`
}

// CrossProjectPlanDependencyQuery paginates incident cross-project dependencies.
type CrossProjectPlanDependencyQuery struct {
	Limit  int
	Cursor string
}

// CrossProjectPlanDependencyPage holds one page of incident cross-project dependencies.
type CrossProjectPlanDependencyPage struct {
	Items      []CrossProjectPlanDependency `json:"items"`
	NextCursor string                       `json:"nextCursor,omitempty"`
}

// UpdateCrossProjectPlanDependencyInput sets or removes a cross-project dependency.
type UpdateCrossProjectPlanDependencyInput struct {
	TargetID       string                   `json:"targetId"`
	Predecessor    CrossProjectPlanEndpoint `json:"predecessor"`
	Revision       PlanActivityRevision     `json:"revision"`
	Kind           string                   `json:"kind,omitempty"`
	Remove         bool                     `json:"remove,omitempty"`
	ScheduleLinked *bool                    `json:"scheduleLinked,omitempty"`
}

// CrossProjectPlanDateRule represents a persisted cross-project date rule.
type CrossProjectPlanDateRule struct {
	ID             string                   `json:"id"`
	Target         CrossProjectPlanEndpoint `json:"target"`
	Source         CrossProjectPlanEndpoint `json:"source"`
	SourceDate     string                   `json:"sourceDate"`
	TargetDate     string                   `json:"targetDate"`
	OffsetWorkdays int                      `json:"offsetWorkdays"`
}

// CrossProjectPlanDateRuleQuery paginates incident cross-project date rules.
type CrossProjectPlanDateRuleQuery struct {
	Cursor string
	Limit  int
}

// CrossProjectPlanDateRulePage holds one page of incident cross-project date rules.
type CrossProjectPlanDateRulePage struct {
	Items      []CrossProjectPlanDateRule `json:"items"`
	NextCursor string                     `json:"nextCursor,omitempty"`
}

// UpdateCrossProjectPlanDateRuleInput sets or removes a cross-project date rule.
type UpdateCrossProjectPlanDateRuleInput struct {
	TargetID       string                      `json:"targetId"`
	Source         CrossProjectPlanEndpoint    `json:"source"`
	Revision       PlanActivityRevision        `json:"revision"`
	SourceDate     string                      `json:"sourceDate"`
	TargetDate     string                      `json:"targetDate"`
	OffsetWorkdays *int                        `json:"offsetWorkdays,omitempty"`
	Remove         bool                        `json:"remove,omitempty"`
	Plans          []CrossProjectPlanReference `json:"plans,omitempty"`
}

// RecordPlanCrossProjectDateRulePresetBinding binds a preset peer key to a concrete endpoint.
type RecordPlanCrossProjectDateRulePresetBinding struct {
	CrossProjectPlanEndpoint
	Key      string               `json:"key"`
	Revision PlanActivityRevision `json:"revision"`
}

// ApplyRecordPlanCrossProjectDateRulePresetsInput applies preset date rules for a plan root.
type ApplyRecordPlanCrossProjectDateRulePresetsInput struct {
	Revision WorkItemRevision                              `json:"revision"`
	Bindings []RecordPlanCrossProjectDateRulePresetBinding `json:"bindings"`
	Plans    []CrossProjectPlanReference                   `json:"plans"`
}

// RecordPlanCrossProjectDateRulePresetsResult reports applied cross-project preset rules.
type RecordPlanCrossProjectDateRulePresetsResult struct {
	RecordID         string           `json:"recordId"`
	Revision         int64            `json:"-"`
	WorkItemRevision WorkItemRevision `json:"revision"`
	ChangedCount     int              `json:"changedCount"`
}

// StagedCrossProjectDateRuleChange reports one cross-project date rule staged by
// preset binding inside a transaction.
type StagedCrossProjectDateRuleChange struct {
	Target CrossProjectPlanReference
	Input  UpdateCrossProjectPlanDateRuleInput
}

// DeliverableSourcePayload carries JSON-encoded work-item creation facts across
// the Phase 2 transitional PlanCoreWriter seam without introducing an L2 import
// cycle between planningkit and configmodel/workitemkit.
type DeliverableSourcePayload struct {
	RecordJSON           json.RawMessage
	IsTask               bool
	ConfigRevision       int64
	NodeFlowJSON         json.RawMessage
	TaskDeliverablesJSON json.RawMessage
	DeliverableBudget    *int
}

// CloneDeliverableIDs returns a shallow copy of ids.
func CloneDeliverableIDs(ids []string) []string {
	return slices.Clone(ids)
}

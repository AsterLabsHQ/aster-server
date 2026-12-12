package planningcontract

import (
	"context"
	"database/sql"
)

// CrossProjectNodeStartActorID is the canonical system actor ID attributed on
// work_item.node_activated audit events emitted by RunNextCrossProjectNodeStart.
const CrossProjectNodeStartActorID = "cross-project-node-start"

// ScheduleRevision binds a schedule origin to one member and the planning inputs.
type ScheduleRevision string

func (r ScheduleRevision) Valid() bool { return WorkItemRevision(r).Valid() }

// ApplyRecordPlanScheduleInput applies a previously previewed single-project schedule.
type ApplyRecordPlanScheduleInput struct {
	RecordPlanScheduleInput
	PreviewHash string `json:"previewHash"`
}

// RecordPlanScheduleScope describes whether a plan root schedules locally or
// jointly across linked plans.
type RecordPlanScheduleScope struct {
	ScopeRevision    ScheduleRevision              `json:"scopeRevision,omitempty"`
	Mode             string                        `json:"mode"`
	CalendarRevision int64                         `json:"calendarRevision"`
	Plans            []RecordPlanScheduleScopePlan `json:"plans"`
}

// RecordPlanScheduleScopePlan summarizes one plan in a discovered schedule scope.
type RecordPlanScheduleScopePlan struct {
	CrossProjectPlanReference
	RecordRevision int64                             `json:"-"`
	PlanRevision   int64                             `json:"planRevision"`
	ActivityCount  int                               `json:"activityCount"`
	Activities     []RecordPlanScheduleScopeActivity `json:"activities"`
}

// RecordPlanScheduleScopeActivity summarizes one activity revision in a discovered scope.
type RecordPlanScheduleScopeActivity struct {
	RowID            string           `json:"rowId"`
	ScheduleRevision ScheduleRevision `json:"scheduleRevision"`
}

// CrossProjectPlanScheduleDuration sets an explicit workday duration for one cross-project activity.
type CrossProjectPlanScheduleDuration struct {
	CrossProjectPlanEndpoint
	Workdays int `json:"workdays"`
}

// CrossProjectPlanScheduleChange carries a single-activity cross-project schedule edit.
type CrossProjectPlanScheduleChange struct {
	CrossProjectPlanEndpoint
	Date                     string                     `json:"date,omitempty"`
	Workdays                 *int                       `json:"workdays,omitempty"`
	PlannedDuration          *RecordPlanPlannedDuration `json:"plannedDuration,omitempty"`
	Schedule                 *Schedule                  `json:"schedule,omitempty"`
	ExpectedScheduleRevision ScheduleRevision           `json:"expectedScheduleRevision,omitempty"`
	ExpectedScopeRevision    ScheduleRevision           `json:"expectedScopeRevision,omitempty"`
	Keep                     []CrossProjectPlanEndpoint `json:"keep,omitempty"`
}

// CrossProjectPlanScheduleInput carries a joint cross-project schedule calculation request.
type CrossProjectPlanScheduleInput struct {
	Plans      []CrossProjectPlanReference        `json:"plans"`
	AnchorDate string                             `json:"anchorDate"`
	Direction  string                             `json:"direction"`
	Durations  []CrossProjectPlanScheduleDuration `json:"durations,omitempty"`
	Fixed      []CrossProjectPlanEndpoint         `json:"fixed,omitempty"`
	Change     *CrossProjectPlanScheduleChange    `json:"change,omitempty"`
}

// CrossProjectPlanSchedulePreview reports the previewed joint schedule across plans.
type CrossProjectPlanSchedulePreview struct {
	PreviewHash      string                                `json:"previewHash"`
	CalendarRevision int64                                 `json:"calendarRevision"`
	Plans            []CrossProjectPlanSchedulePlanPreview `json:"plans"`
}

// CrossProjectPlanSchedulePlanPreview reports one plan's previewed items.
type CrossProjectPlanSchedulePlanPreview struct {
	ProjectID      string                         `json:"projectId"`
	RecordID       string                         `json:"recordId"`
	RecordRevision int64                          `json:"-"`
	PlanRevision   int64                          `json:"planRevision"`
	Items          []CrossProjectPlanScheduleItem `json:"items"`
}

// CrossProjectPlanScheduleItem extends a schedule item with cross-project related endpoints.
type CrossProjectPlanScheduleItem struct {
	RecordPlanScheduleItem
	RelatedActivities []CrossProjectPlanEndpoint `json:"relatedActivities,omitempty"`
}

// ApplyCrossProjectPlanScheduleInput applies a previously previewed joint schedule.
type ApplyCrossProjectPlanScheduleInput struct {
	CrossProjectPlanScheduleInput
	PreviewHash string `json:"previewHash"`
}

// CrossProjectPlanScheduleApplyResult reports the applied joint schedule across plans.
type CrossProjectPlanScheduleApplyResult struct {
	CalendarRevision int64                                `json:"calendarRevision"`
	ChangedCount     int                                  `json:"changedCount"`
	Plans            []CrossProjectPlanSchedulePlanResult `json:"plans"`
	ApplicationID    string                               `json:"applicationId,omitempty"`
}

// CrossProjectPlanSchedulePlanResult reports one plan's committed schedule counters.
type CrossProjectPlanSchedulePlanResult struct {
	ProjectID      string `json:"projectId"`
	RecordID       string `json:"recordId"`
	RecordRevision int64  `json:"-"`
	PlanRevision   int64  `json:"planRevision"`
	ChangedCount   int    `json:"changedCount"`
}

// NodeStartEventProof authorizes system attribution on work_item.node_activated
// events emitted inside a cross-project node start reconciliation transaction.
type NodeStartEventProof struct {
	Tx         *sql.Tx
	TenantID   string
	ProjectID  string
	RecordID   string
	Revision   int64
	WorkflowID string
	NodeID     string
	Attempt    int
}

type nodeStartEventProofKey struct{}

// WithNodeStartEventProof attaches proof to ctx for event attribution verification.
func WithNodeStartEventProof(ctx context.Context, proof NodeStartEventProof) context.Context {
	return context.WithValue(ctx, nodeStartEventProofKey{}, proof)
}

// NodeStartEventProofFrom returns the node-start event attribution proof on ctx, if any.
func NodeStartEventProofFrom(ctx context.Context) (NodeStartEventProof, bool) {
	proof, ok := ctx.Value(nodeStartEventProofKey{}).(NodeStartEventProof)
	return proof, ok
}

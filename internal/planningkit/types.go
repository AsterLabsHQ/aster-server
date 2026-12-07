package planningkit

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"ones.local/backend/internal/platform/errs"
	platformid "ones.local/backend/internal/platform/id"
)

const (
	MaxProjectCrossProjectDateRuleBindings         = 128
	InvalidProjectCrossProjectDateRuleBindingsCode = "invalid_project_cross_project_date_rule_bindings"
	MaxCrossProjectSchedulePlans                   = 8

	NodeScheduleModeNodeTotal = "node_total"
	NodeScheduleModePerPerson = "per_person"
	NodeScheduleModeDynamic   = "dynamic"
)

var configIdentifier = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// CrossProjectPlanEndpoint identifies a peer project plan activity endpoint.
type CrossProjectPlanEndpoint struct {
	ProjectID    string `json:"projectId"`
	RootRecordID string `json:"rootRecordId"`
	ActivityID   string `json:"activityId"`
}

// CrossProjectPlanReference identifies a root work-item plan in a project.
type CrossProjectPlanReference struct {
	ProjectID string `json:"projectId"`
	RecordID  string `json:"recordId"`
}

// ProjectCrossProjectDateRuleSlot identifies one (workflow, peerKey) slot on a
// project definition that may hold a default cross-project date rule binding.
type ProjectCrossProjectDateRuleSlot struct {
	WorkflowID string `json:"workflowId"`
	Key        string `json:"key"`
}

// CrossProjectDateRuleBinding binds one project workflow date-rule slot to a
// peer project plan activity endpoint.
type CrossProjectDateRuleBinding struct {
	WorkflowID string `json:"workflowId"`
	Key        string `json:"key"`
	CrossProjectPlanEndpoint
}

// ProjectCrossProjectDateRuleBinding aliases CrossProjectDateRuleBinding for
// callers using the project-scoped DTO name.
type ProjectCrossProjectDateRuleBinding = CrossProjectDateRuleBinding

// Slot returns the (workflowId, key) coordinate targeted by binding.
func (binding CrossProjectDateRuleBinding) Slot() ProjectCrossProjectDateRuleSlot {
	return ProjectCrossProjectDateRuleSlot{WorkflowID: binding.WorkflowID, Key: binding.Key}
}

// ProjectCrossProjectDateRuleBindings is the read/write projection of a
// project's cross-project date-rule default bindings.
type ProjectCrossProjectDateRuleBindings struct {
	Revision       int64                             `json:"revision"`
	ConfigRevision int64                             `json:"configRevision"`
	Bindings       []CrossProjectDateRuleBinding     `json:"bindings"`
	Slots          []ProjectCrossProjectDateRuleSlot `json:"slots"`
	Unavailable    []ProjectCrossProjectDateRuleSlot `json:"unavailable,omitempty"`
}

// ReplaceProjectCrossProjectDateRuleBindingsInput replaces the complete set of
// cross-project date-rule default bindings for a project at an expected revision.
type ReplaceProjectCrossProjectDateRuleBindingsInput struct {
	ExpectedRevision       int64                         `json:"expectedRevision"`
	ExpectedConfigRevision *int64                        `json:"expectedConfigRevision,omitempty"`
	Bindings               []CrossProjectDateRuleBinding `json:"bindings"`
}

// DateRuleBindingVersion captures the peer plan revisions observed during
// binding verification and project-creation preview confirmation.
type DateRuleBindingVersion struct {
	ConfigRevision   int64
	RootRevision     int64
	PlanRevision     int64
	ActivityRevision int64
}

// WorkItemRevision compares the current work item facts the caller can read.
type WorkItemRevision string

// Valid reports whether revision is a canonical lowercase SHA-256 hex digest.
func (revision WorkItemRevision) Valid() bool {
	text := string(revision)
	decoded, err := hex.DecodeString(text)
	return err == nil && len(decoded) == sha256.Size && hex.EncodeToString(decoded) == text
}

// NodePersonalPlanRevision compares the planning facts visible to this caller.
type NodePersonalPlanRevision string

// Valid reports whether revision is a canonical lowercase SHA-256 hex digest.
func (revision NodePersonalPlanRevision) Valid() bool {
	return WorkItemRevision(revision).Valid()
}

// Schedule carries optional planned start/due dates and estimate minutes.
type Schedule struct {
	StartDate       string `json:"startDate,omitempty"`
	DueDate         string `json:"dueDate,omitempty"`
	EstimateMinutes *int   `json:"estimateMinutes,omitempty"`
}

// Columns unpacks schedule fields for SQL statements, treating nil as empty.
func (schedule *Schedule) Columns() (string, string, *int) {
	if schedule == nil {
		return "", "", nil
	}
	return schedule.StartDate, schedule.DueDate, schedule.EstimateMinutes
}

// Equal reports whether schedule and other represent identical schedule values.
func (schedule *Schedule) Equal(other *Schedule) bool {
	if schedule == nil || other == nil {
		return schedule == other
	}
	if schedule.StartDate != other.StartDate || schedule.DueDate != other.DueDate {
		return false
	}
	if schedule.EstimateMinutes == nil || other.EstimateMinutes == nil {
		return schedule.EstimateMinutes == other.EstimateMinutes
	}
	return *schedule.EstimateMinutes == *other.EstimateMinutes
}

// ValidScheduleDate reports whether value is empty or a valid YYYY-MM-DD date.
func ValidScheduleDate(value string) bool {
	if value == "" {
		return true
	}
	date, err := time.Parse(time.DateOnly, value)
	return err == nil && date.Year() > 0 && date.Format(time.DateOnly) == value
}

// NormalizeSchedule validates and normalizes a planned schedule value.
func NormalizeSchedule(schedule *Schedule) (*Schedule, error) {
	if schedule == nil || (schedule.StartDate == "" && schedule.DueDate == "" && schedule.EstimateMinutes == nil) {
		return nil, nil
	}
	if !ValidScheduleDate(schedule.StartDate) || !ValidScheduleDate(schedule.DueDate) {
		return nil, errs.Invalid("invalid_schedule_date", "排期日期须为有效的 YYYY-MM-DD 日期")
	}
	if schedule.StartDate != "" && schedule.DueDate != "" && schedule.StartDate > schedule.DueDate {
		return nil, errs.Invalid("invalid_schedule_range", "截止日期不能早于开始日期")
	}
	if schedule.EstimateMinutes != nil && (*schedule.EstimateMinutes < 0 || *schedule.EstimateMinutes > 525600) {
		return nil, errs.Invalid("invalid_estimate_minutes", "预计工时须为 0 至 525600 分钟")
	}
	return schedule, nil
}

// RecordNodeDynamicPlan summarizes runtime dynamic allocation for a workflow node.
type RecordNodeDynamicPlan struct {
	BaselineEstimateMinutes      *int64 `json:"baselineEstimateMinutes,omitempty"`
	VisibleTaskCount             int    `json:"visibleTaskCount"`
	ParticipantCount             int    `json:"participantCount"`
	TaskEstimateMinutes          int64  `json:"taskEstimateMinutes"`
	AllocatedEstimateMinutes     int64  `json:"allocatedEstimateMinutes"`
	UnallocatedEstimateMinutes   int64  `json:"unallocatedEstimateMinutes"`
	OverAllocatedEstimateMinutes int64  `json:"overAllocatedEstimateMinutes"`
}

// RecordNodePersonalPlan is the caller-scoped projection of a workflow node's
// planning mode, summary, own schedule, and mutation capabilities.
type RecordNodePersonalPlan struct {
	Mode             string                   `json:"mode"`
	ConfiguredMode   string                   `json:"configuredMode"`
	RecordRevision   WorkItemRevision         `json:"recordRevision"`
	Revision         NodePersonalPlanRevision `json:"revision"`
	Summary          *Schedule                `json:"summary,omitempty"`
	OwnSchedule      *Schedule                `json:"ownSchedule,omitempty"`
	Dynamic          *RecordNodeDynamicPlan   `json:"dynamic,omitempty"`
	CanEditOwn       bool                     `json:"canEditOwn"`
	CanChangeMode    bool                     `json:"canChangeMode"`
	ContributorCount int                      `json:"contributorCount"`
}

// UpdateRecordNodePersonalPlanInput updates either the node's schedule mode or
// the caller's own personal schedule under optimistic concurrency tokens.
type UpdateRecordNodePersonalPlanInput struct {
	RecordRevision WorkItemRevision         `json:"recordRevision"`
	Revision       NodePersonalPlanRevision `json:"revision"`
	Mode           string                   `json:"mode,omitempty"`
	Schedule       *Schedule                `json:"schedule,omitempty"`
	ScheduleSet    bool                     `json:"-"`
}

// ParsePlanActivityEndpoint parses a canonical plan activity identifier
// ("record:<uuidv7>" or "node:<uuidv7>:<nodeId>").
func ParsePlanActivityEndpoint(id string) (recordID, nodeID string, ok bool) {
	if rID, cut := strings.CutPrefix(id, "record:"); cut && platformid.IsValidUUIDv7(rID) {
		return rID, "", true
	}
	if payload, cut := strings.CutPrefix(id, "node:"); cut {
		rID, nID, found := strings.Cut(payload, ":")
		if found && platformid.IsValidUUIDv7(rID) && configIdentifier.MatchString(nID) {
			return rID, nID, true
		}
	}
	return "", "", false
}

// CompareCrossProjectDateRuleSlots defines the canonical ordering of date-rule slots.
func CompareCrossProjectDateRuleSlots(a, b ProjectCrossProjectDateRuleSlot) int {
	return cmp.Or(cmp.Compare(a.WorkflowID, b.WorkflowID), cmp.Compare(a.Key, b.Key))
}

// NormalizeCrossProjectDateRuleBindings validates, deduplicates, and sorts
// cross-project date rule bindings into canonical slot order.
func NormalizeCrossProjectDateRuleBindings(projectID string, bindings []CrossProjectDateRuleBinding) ([]CrossProjectDateRuleBinding, error) {
	if len(bindings) > MaxProjectCrossProjectDateRuleBindings {
		return nil, errs.Invalid(InvalidProjectCrossProjectDateRuleBindingsCode, "项目最多支持 128 条日期规则绑定")
	}
	result := slices.Clone(bindings)
	slices.SortFunc(result, func(a, b CrossProjectDateRuleBinding) int {
		return CompareCrossProjectDateRuleSlots(a.Slot(), b.Slot())
	})
	var workflowID string
	peers := make(map[CrossProjectPlanReference]bool)
	for index, binding := range result {
		_, _, valid := ParsePlanActivityEndpoint(binding.ActivityID)
		if !valid || !configIdentifier.MatchString(binding.WorkflowID) || !configIdentifier.MatchString(binding.Key) ||
			!configIdentifier.MatchString(binding.ProjectID) || !platformid.IsValidUUIDv7(binding.RootRecordID) || binding.ProjectID == projectID ||
			(index > 0 && binding.Slot() == result[index-1].Slot()) {
			return nil, errs.Invalid(InvalidProjectCrossProjectDateRuleBindingsCode, "绑定须包含唯一流程关联键及其他项目的有效活动")
		}
		if binding.WorkflowID != workflowID {
			workflowID = binding.WorkflowID
			clear(peers)
		}
		peers[CrossProjectPlanReference{ProjectID: binding.ProjectID, RecordID: binding.RootRecordID}] = true
		if len(peers) >= MaxCrossProjectSchedulePlans {
			return nil, errs.Invalid(InvalidProjectCrossProjectDateRuleBindingsCode, "每个流程最多绑定 7 个对端计划根，须为新工作项保留一个计划位置")
		}
	}
	return result, nil
}

// ValidateCrossProjectDateRuleBindingSlots verifies that bindings match the
// project definition's slots and that every configured workflow binds all of
// its slots completely.
func ValidateCrossProjectDateRuleBindingSlots(bindings []CrossProjectDateRuleBinding, slots []ProjectCrossProjectDateRuleSlot) error {
	selected := make(map[ProjectCrossProjectDateRuleSlot]bool, len(bindings))
	workflows := make(map[string]bool)
	for _, binding := range bindings {
		selected[binding.Slot()] = true
		workflows[binding.WorkflowID] = true
	}
	for _, slot := range slots {
		if workflows[slot.WorkflowID] && !selected[slot] {
			return errs.Invalid(InvalidProjectCrossProjectDateRuleBindingsCode, "设置默认值的流程须绑定全部日期规则关联键")
		}
		delete(selected, slot)
	}
	if len(selected) > 0 {
		return errs.Invalid(InvalidProjectCrossProjectDateRuleBindingsCode, "日期规则绑定必须使用当前定义中的流程和关联键")
	}
	return nil
}

// ProjectCrossProjectDateRuleBindingUnavailable returns the canonical 409
// conflict used when any referenced peer project or activity is unavailable.
func ProjectCrossProjectDateRuleBindingUnavailable() *errs.Error {
	return &errs.Error{
		Code:    "project_cross_project_date_rule_binding_unavailable",
		Message: "至少一个绑定活动不可用或缺少编辑权限",
		Status:  http.StatusConflict,
	}
}

// IsProjectCrossProjectDateRuleBindingUnavailable reports whether err indicates
// an unauthorized, missing, unpublished, or otherwise unavailable peer binding.
func IsProjectCrossProjectDateRuleBindingUnavailable(err error) bool {
	var domain *errs.Error
	return errors.As(err, &domain) &&
		(domain.Status == http.StatusForbidden ||
			domain.Status == http.StatusNotFound ||
			domain.Code == "project_cross_project_date_rule_binding_unavailable" ||
			domain.Code == "project_unpublished")
}

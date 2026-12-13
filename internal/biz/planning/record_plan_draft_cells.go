package planning

import "github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"

type RecordPlanDraftRebasedBase struct {
	Dependencies *[]PlanActivityDependency                                                     `json:"-"`
	Links        map[configmodel.ProjectPlanDeliverableRelation]RecordPlanDraftDeliverableLink `json:"-"`
}

const (
	PlanDraftDates        = "dates"
	PlanDraftEstimate     = "estimate"
	PlanDraftDuration     = "plannedDuration"
	PlanDraftAssignees    = "assignees"
	PlanDraftDependencies = "dependencies"
	PlanDraftDeliverables = "deliverables"
)

func (edit RecordPlanDraftEdit) Empty() bool { return !edit.HasSchedule() && !edit.HasDetails() }

func (edit RecordPlanDraftEdit) HasSchedule() bool {
	return edit.Dates != nil || edit.Estimate != nil || edit.PlannedDuration != nil
}

func (edit RecordPlanDraftEdit) HasDetails() bool {
	return edit.Assignees != nil || edit.Dependencies != nil || edit.Deliverables != nil
}

func (edit RecordPlanDraftEdit) CanRevert(field string) bool {
	switch field {
	case PlanDraftDates:
		return edit.Dates == nil
	case PlanDraftEstimate:
		return edit.Estimate == nil
	case PlanDraftDuration:
		return edit.PlannedDuration == nil
	case PlanDraftAssignees:
		return edit.Assignees == nil
	case PlanDraftDependencies:
		return edit.Dependencies == nil
	case PlanDraftDeliverables:
		return edit.Deliverables == nil
	default:
		return false
	}
}

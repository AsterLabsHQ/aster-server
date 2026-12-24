package model

import "time"

// PlanAccessContext carries already-authorized caller access flags into
// the planning repository for draft and schedule operations.
type PlanAccessContext struct {
	Actor         Actor
	ProjectID     string
	Admin         bool
	ProjectEditor bool
	Writing       bool
}

// PlanRowCore carries the non-configmodel fields of a plan tree row shared
// by planning, draft publication, and schedule projections.
type PlanRowCore struct {
	ID                          string
	ParentID                    string
	RecordID                    string
	RecordRevision              int64
	WorkItemRevision            WorkItemRevision
	ActivityRevision            PlanActivityRevision
	NodeID                      string
	MilestoneID                 string
	IsMilestone                 bool
	Kind                        string
	Title                       string
	Status                      string
	StatusName                  string
	StatusCategory              string
	StatusColor                 string
	Schedule                    *Schedule
	BaseDurationWorkdays        *int
	PlannedDurationWorkdays     *int
	PredecessorIDs              []string
	TaskDependencies            []TaskDependency
	CanEditTaskDependencies     bool
	ActivityDependencies        []PlanActivityDependency
	CanEditActivityDependencies bool
	CanEditDraftAssignees       bool
	CanCoverTaskDates           bool
	CanEditMilestoneDue         bool
	AssigneeIDs                 []string
	GeneratedDeliverables       []RecordPlanGeneratedDeliverable
	ActualStartAt               *time.Time
	ActualEndAt                 *time.Time
	CriticalPath                *RecordPlanRowCriticalPath
	BaselineSchedule            *Schedule
	ElementsTotal               *int
	ElementsSatisfied           *int
	ElementsBlocking            *int
	NodeScheduleVisible         bool
}

// AutomationCause identifies the automation run that triggered a dependency completion.
type AutomationCause struct {
	ProjectID string
	RunID     string
}

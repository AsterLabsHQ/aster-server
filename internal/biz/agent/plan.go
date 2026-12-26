package agent

import (
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

const (
	maxPlanSteps     = 50
	maxPlanStepTitle = 200

	planStepActive = "active"
)

var planStepStatuses = []string{"pending", planStepActive, "completed", "failed", "skipped"}

// PlanStep is one step of a plan. Its ID stays the same in later versions of
// the plan.
type PlanStep struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

// RunPlan is the last plan that a run reported. Only the triggering member
// sees the steps; the progress is visible to every reader of the run.
type RunPlan struct {
	Attempt        int        `json:"attempt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
	TotalSteps     int        `json:"totalSteps"`
	CompletedSteps int        `json:"completedSteps"`
	CurrentStep    int        `json:"currentStep,omitempty"`
	Steps          []PlanStep `json:"steps,omitempty"`
}

// ValidPlanSteps reports whether steps form a complete plan.
func ValidPlanSteps(steps []PlanStep) bool {
	seen := make(map[string]bool, len(steps))
	for _, step := range steps {
		if !validate.ConfigIdentifier(step.ID) || !SafeConfigText(step.ID) || seen[step.ID] || !slices.Contains(planStepStatuses, step.Status) ||
			!SafeConfigText(step.Title) || strings.ContainsAny(step.Title, "\r\n\t") || utf8.RuneCountInString(step.Title) > maxPlanStepTitle {
			return false
		}
		seen[step.ID] = true
	}
	return len(steps) > 0 && len(steps) <= maxPlanSteps
}

// Summarize fills in the progress from the steps.
func (plan *RunPlan) Summarize() {
	plan.TotalSteps, plan.CompletedSteps, plan.CurrentStep = len(plan.Steps), 0, 0
	for i, step := range plan.Steps {
		switch step.Status {
		case "completed", "skipped":
			plan.CompletedSteps++
		case planStepActive:
			if plan.CurrentStep == 0 {
				plan.CurrentStep = i + 1
			}
		}
	}
}

// PendingQuestion is the question that a run waits for. Only the triggering
// member sees its text.
type PendingQuestion struct {
	Seq      int64  `json:"seq"`
	Question string `json:"question,omitempty"`
}

// RunControl is what decides which actions a member may take on a run.
type RunControl struct {
	Owner, Admin bool
	// Editor tells that the member may edit the project. The agent needs that
	// right of the triggering member to go on.
	Editor bool
	// Unstopped tells that a released process was not confirmed to have ended.
	Unstopped bool
}

// AllowedActions lists the actions that the member may take in this state.
// The action itself checks again, also whether the agent still has access.
func (r Run) AllowedActions(control RunControl) []string {
	actions := []string{}
	if !RunActive(r.Status) || !control.Owner && !control.Admin {
		return actions
	}
	if control.Owner && control.Editor && r.Status == "waiting_input" && r.PendingQuestion != nil {
		actions = append(actions, "answer")
	}
	if r.Status != "suspended" {
		actions = append(actions, "suspend")
	} else if control.Editor && !control.Unstopped {
		actions = append(actions, "resume")
	}
	return append(actions, "cancel")
}

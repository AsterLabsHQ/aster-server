package automation

import automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"

type (
	AutomationPreviewInput = automationmodel.AutomationPreviewInput
	AutomationPreview      = automationmodel.AutomationPreview
	AutomationRunPage      = automationmodel.AutomationRunPage
)

const (
	TransitionSourceMismatchCode = "transition_source_mismatch"
	NotificationNoRecipientsCode = "automation_notification_no_recipients"
)

type RunOutcome struct {
	Status         string
	ReasonCode     string
	ResultRecordID string
	Steps          []automationmodel.AutomationRunStep
	preview        bool
	created        bool
}

func NewRunOutcome(actions []automationmodel.AutomationAction, preview bool) *RunOutcome {
	steps := make([]automationmodel.AutomationRunStep, len(actions))
	for i, action := range actions {
		steps[i] = automationmodel.AutomationRunStep{Kind: action.Kind, Status: "skipped"}
	}
	return &RunOutcome{Status: "skipped", Steps: steps, preview: preview}
}

func (run *RunOutcome) Record(index int, resultID, code string) automationmodel.AutomationRunStep {
	step := &run.Steps[index]
	switch code {
	case "":
		step.Status, step.ResultRecordID = "succeeded", resultID
		if run.preview {
			step.Status = "would_apply"
		}
		run.Status, run.ReasonCode = step.Status, ""
		// The first creation takes precedence over a change to the source.
		if resultID != "" && (run.ResultRecordID == "" || !run.created && step.Kind == "create_record") {
			run.ResultRecordID, run.created = resultID, step.Kind == "create_record"
		}
	case TransitionSourceMismatchCode, NotificationNoRecipientsCode, "automation_notification_source_node_mismatch",
		"automation_already_assigned", "automation_assignees_unchanged":
		step.ReasonCode = code
		if run.Status == "skipped" && run.ReasonCode == "" {
			run.ReasonCode = code
		}
	default:
		run.Fail(index, code)
	}
	return *step
}

func (run *RunOutcome) Fail(index int, code string) {
	// Only a real run rolls back the effects of earlier steps.
	if !run.preview {
		for i, step := range run.Steps {
			run.Steps[i] = automationmodel.AutomationRunStep{Kind: step.Kind, Status: "skipped"}
		}
		run.ResultRecordID, run.created = "", false
	}
	run.Steps[index].Status, run.Steps[index].ReasonCode = "failed", code
	run.Status, run.ReasonCode = "failed", code
}

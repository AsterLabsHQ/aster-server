package automation

import (
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
)

func TestRunOutcome(t *testing.T) {
	actions := []automationmodel.AutomationAction{
		{Kind: "transition_status"}, {Kind: "set_fields"}, {Kind: "send_notification"}, {Kind: "create_record"},
	}
	for _, tc := range []struct {
		preview bool
		success string
	}{
		{true, "would_apply"},
		{false, "succeeded"},
	} {
		t.Run(tc.success, func(t *testing.T) {
			run := NewRunOutcome(actions, tc.preview)
			run.Record(0, "", TransitionSourceMismatchCode)
			run.Record(1, "", "")
			run.Record(2, "", NotificationNoRecipientsCode)
			if run.Status != tc.success || run.ReasonCode != "" || run.Steps[1].Status != tc.success ||
				run.Steps[2].Status != "skipped" || run.Steps[2].ReasonCode != NotificationNoRecipientsCode {
				t.Fatalf("mixed result = %+v", run)
			}
			run = NewRunOutcome(actions, tc.preview)
			run.Record(0, "", TransitionSourceMismatchCode)
			run.Record(1, "", "")
			step := run.Record(2, "", "record_not_found")
			if step.Status != "failed" || run.Status != "failed" || run.ReasonCode != "record_not_found" ||
				run.Steps[3].Kind != "create_record" || run.Steps[3].Status != "skipped" {
				t.Fatalf("failed result = %+v", run)
			}
			if tc.preview {
				if run.Steps[0].ReasonCode != TransitionSourceMismatchCode || run.Steps[1].Status != "would_apply" {
					t.Fatalf("preview lost earlier evidence: %+v", run)
				}
			} else if run.Steps[0].ReasonCode != "" || run.Steps[1].Status != "skipped" {
				t.Fatalf("rolled back steps retained: %+v", run)
			}
		})
	}
	skipped := NewRunOutcome([]automationmodel.AutomationAction{{Kind: "transition_status"}, {Kind: "send_notification"}}, false)
	skipped.Record(0, "", TransitionSourceMismatchCode)
	skipped.Record(1, "", "automation_notification_source_node_mismatch")
	if skipped.Status != "skipped" || skipped.ReasonCode != TransitionSourceMismatchCode {
		t.Fatalf("all skipped result = %+v", skipped)
	}
}

func TestRunOutcomeCreatedRecordAndReloadFailure(t *testing.T) {
	run := NewRunOutcome([]automationmodel.AutomationAction{
		{Kind: "set_fields"}, {Kind: "create_record"}, {Kind: "create_record"}, {Kind: "set_dates"},
	}, false)
	run.Record(0, "source", "")
	run.Record(1, "first", "")
	run.Record(2, "second", "")
	if run.ResultRecordID != "first" || run.Steps[2].ResultRecordID != "second" {
		t.Fatalf("record selection = %+v", run)
	}
	run.Fail(2, "record_not_found")
	if run.Status != "failed" || run.ResultRecordID != "" || run.Steps[2].Status != "failed" {
		t.Fatalf("reload failure = %+v", run)
	}
	for _, step := range run.Steps {
		if step.ResultRecordID != "" {
			t.Fatalf("rolled back record = %+v", step)
		}
	}
}

func TestRunOutcomeAssignment(t *testing.T) {
	actions := []automationmodel.AutomationAction{{Kind: automationmodel.AutomationSetAssignees}, {Kind: "set_dates"}}
	for _, code := range []string{"automation_already_assigned", "automation_assignees_unchanged"} {
		run := NewRunOutcome(actions, false)
		step := run.Record(0, "", code)
		if step.Status != "skipped" || step.ReasonCode != code || run.Status != "skipped" {
			t.Fatalf("unexpected assignment skip: %+v", run)
		}
		run.Record(1, "source", "")
		if run.Status != "succeeded" || run.ReasonCode != "" || run.Steps[0].ReasonCode != code {
			t.Fatalf("skip prevented the next step: %+v", run)
		}
	}
	run := NewRunOutcome(actions, false)
	run.Record(0, "source", "")
	run.Steps[0].AssigneeResult = &automationmodel.AutomationAssigneeResult{AssignedCount: 2}
	run.Record(1, "", "invalid_schedule")
	if run.Status != "failed" || run.Steps[0].AssigneeResult != nil || run.ResultRecordID != "" {
		t.Fatalf("rolled-back assignment survived: %+v", run)
	}
	for _, code := range []string{"automation_no_eligible_assignees", "automation_assignment_forbidden"} {
		run := NewRunOutcome(actions, true)
		if step := run.Record(0, "", code); step.Status != "failed" || run.ReasonCode != code || run.Steps[1].Status != "skipped" {
			t.Fatalf("unexpected preview failure: %+v", run)
		}
	}
}

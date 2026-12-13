package model

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

const (
	testUUIDv7A = "01961409-0ed9-720a-902a-100000000001"
	testUUIDv7B = "01961409-0ed9-720a-902a-100000000002"
)

func TestParsePlanActivityEndpoint(t *testing.T) {
	t.Parallel()
	if rec, node, ok := ParsePlanActivityEndpoint("record:" + testUUIDv7A); !ok || rec != testUUIDv7A || node != "" {
		t.Fatalf("expected valid record endpoint, got rec=%q node=%q ok=%v", rec, node, ok)
	}
	if rec, node, ok := ParsePlanActivityEndpoint("node:" + testUUIDv7A + ":review"); !ok || rec != testUUIDv7A || node != "review" {
		t.Fatalf("expected valid node endpoint, got rec=%q node=%q ok=%v", rec, node, ok)
	}
	for _, bad := range []string{
		"",
		"record:not-a-uuid",
		"record:01961409-0ed9-420a-902a-100000000001",
		"node:" + testUUIDv7A,
		"node:" + testUUIDv7A + ":",
		"node:" + testUUIDv7A + ":bad node",
		"task:" + testUUIDv7A,
	} {
		if _, _, ok := ParsePlanActivityEndpoint(bad); ok {
			t.Fatalf("accepted invalid activity endpoint %q", bad)
		}
	}
}

func TestNormalizeCrossProjectDateRuleBindings(t *testing.T) {
	t.Parallel()
	b := CrossProjectDateRuleBinding{
		WorkflowID: "flow-b",
		Key:        "upstream",
		CrossProjectPlanEndpoint: CrossProjectPlanEndpoint{
			ProjectID:    "peer-b",
			RootRecordID: testUUIDv7B,
			ActivityID:   "record:" + testUUIDv7B,
		},
	}
	a := CrossProjectDateRuleBinding{
		WorkflowID: "flow-a",
		Key:        "downstream",
		CrossProjectPlanEndpoint: CrossProjectPlanEndpoint{
			ProjectID:    "peer-a",
			RootRecordID: testUUIDv7A,
			ActivityID:   "node:" + testUUIDv7A + ":build",
		},
	}
	normalized, err := NormalizeCrossProjectDateRuleBindings("local", []CrossProjectDateRuleBinding{b, a})
	if err != nil {
		t.Fatalf("normalize valid bindings failed: %v", err)
	}
	if !slices.Equal(normalized, []CrossProjectDateRuleBinding{a, b}) {
		t.Fatalf("bindings were not canonically sorted: %+v", normalized)
	}

	// Reject self-project reference.
	if _, err := NormalizeCrossProjectDateRuleBindings("peer-a", []CrossProjectDateRuleBinding{a}); !errs.HasCode(err, InvalidProjectCrossProjectDateRuleBindingsCode) {
		t.Fatalf("expected self-project rejection, got %v", err)
	}

	// Reject duplicate slot.
	if _, err := NormalizeCrossProjectDateRuleBindings("local", []CrossProjectDateRuleBinding{a, a}); !errs.HasCode(err, InvalidProjectCrossProjectDateRuleBindingsCode) {
		t.Fatalf("expected duplicate slot rejection, got %v", err)
	}

	// Allow 7 distinct peer plans in one workflow and reject 8.
	seven := make([]CrossProjectDateRuleBinding, 7)
	for i := range seven {
		seven[i] = CrossProjectDateRuleBinding{
			WorkflowID: "flow-a",
			Key:        fmt.Sprintf("peer-%d", i),
			CrossProjectPlanEndpoint: CrossProjectPlanEndpoint{
				ProjectID:    fmt.Sprintf("proj-%d", i),
				RootRecordID: testUUIDv7A,
				ActivityID:   "record:" + testUUIDv7A,
			},
		}
	}
	if _, err := NormalizeCrossProjectDateRuleBindings("local", seven); err != nil {
		t.Fatalf("7 peer plans should be accepted, got %v", err)
	}
	eight := append(slices.Clone(seven), CrossProjectDateRuleBinding{
		WorkflowID: "flow-a",
		Key:        "peer-7",
		CrossProjectPlanEndpoint: CrossProjectPlanEndpoint{
			ProjectID:    "proj-7",
			RootRecordID: testUUIDv7A,
			ActivityID:   "record:" + testUUIDv7A,
		},
	})
	if _, err := NormalizeCrossProjectDateRuleBindings("local", eight); !errs.HasCode(err, InvalidProjectCrossProjectDateRuleBindingsCode) {
		t.Fatalf("8 peer plans in one workflow should be rejected, got %v", err)
	}
}

func TestValidateCrossProjectDateRuleBindingSlots(t *testing.T) {
	t.Parallel()
	slots := []ProjectCrossProjectDateRuleSlot{
		{WorkflowID: "w1", Key: "k1"},
		{WorkflowID: "w1", Key: "k2"},
		{WorkflowID: "w2", Key: "k1"},
	}
	b1 := CrossProjectDateRuleBinding{WorkflowID: "w1", Key: "k1"}
	b2 := CrossProjectDateRuleBinding{WorkflowID: "w1", Key: "k2"}
	unknown := CrossProjectDateRuleBinding{WorkflowID: "w1", Key: "missing"}

	if err := ValidateCrossProjectDateRuleBindingSlots(nil, slots); err != nil {
		t.Fatalf("empty bindings should be valid: %v", err)
	}
	if err := ValidateCrossProjectDateRuleBindingSlots([]CrossProjectDateRuleBinding{b1, b2}, slots); err != nil {
		t.Fatalf("complete single-workflow bindings should be valid: %v", err)
	}
	if err := ValidateCrossProjectDateRuleBindingSlots([]CrossProjectDateRuleBinding{b1}, slots); !errs.HasCode(err, InvalidProjectCrossProjectDateRuleBindingsCode) {
		t.Fatalf("partial workflow binding should fail, got %v", err)
	}
	if err := ValidateCrossProjectDateRuleBindingSlots([]CrossProjectDateRuleBinding{b1, b2, unknown}, slots); !errs.HasCode(err, InvalidProjectCrossProjectDateRuleBindingsCode) {
		t.Fatalf("unknown slot binding should fail, got %v", err)
	}
}

func TestScheduleAndRevisionHelpers(t *testing.T) {
	t.Parallel()
	validRev := strings.Repeat("a", 64)
	if !WorkItemRevision(validRev).Valid() || !NodePersonalPlanRevision(validRev).Valid() {
		t.Fatal("valid 64-hex revision rejected")
	}
	if WorkItemRevision(strings.ToUpper(validRev)).Valid() || NodePersonalPlanRevision("short").Valid() {
		t.Fatal("invalid revision accepted")
	}

	minutes := 90
	norm, err := NormalizeSchedule(&Schedule{StartDate: "2026-12-01", DueDate: "2026-12-05", EstimateMinutes: &minutes})
	if err != nil || norm == nil || !norm.Equal(&Schedule{StartDate: "2026-12-01", DueDate: "2026-12-05", EstimateMinutes: &minutes}) {
		t.Fatalf("unexpected normalized schedule: %+v, err=%v", norm, err)
	}
	if empty, err := NormalizeSchedule(&Schedule{}); err != nil || empty != nil {
		t.Fatalf("empty schedule should normalize to nil, got %+v, err=%v", empty, err)
	}
	if _, err := NormalizeSchedule(&Schedule{StartDate: "2026-12-05", DueDate: "2026-12-01"}); !errs.HasCode(err, "invalid_schedule_range") {
		t.Fatalf("inverted dates should fail, got %v", err)
	}
	neg := -1
	if _, err := NormalizeSchedule(&Schedule{EstimateMinutes: &neg}); !errs.HasCode(err, "invalid_estimate_minutes") {
		t.Fatalf("negative estimate should fail, got %v", err)
	}

	if !IsProjectCrossProjectDateRuleBindingUnavailable(ProjectCrossProjectDateRuleBindingUnavailable()) ||
		!IsProjectCrossProjectDateRuleBindingUnavailable(errs.Forbidden("x", "x")) ||
		!IsProjectCrossProjectDateRuleBindingUnavailable(errs.NotFound("x", "x")) ||
		!IsProjectCrossProjectDateRuleBindingUnavailable(errs.Conflict("project_unpublished", "x")) {
		t.Fatal("expected unavailable classification")
	}
	if IsProjectCrossProjectDateRuleBindingUnavailable(errs.Invalid("bad", "bad")) ||
		IsProjectCrossProjectDateRuleBindingUnavailable(errs.New(http.StatusInternalServerError, "boom", "boom")) {
		t.Fatal("non-unavailable error misclassified as unavailable")
	}
}

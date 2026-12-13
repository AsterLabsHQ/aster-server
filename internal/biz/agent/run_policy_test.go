package agent

import (
	"math"
	"slices"
	"strings"
	"testing"
)

func TestRunStateMachine(t *testing.T) {
	edges := map[string]string{
		"queued":        "claimed suspended failed cancelled",
		"claimed":       "queued running suspended failed cancelled",
		"running":       "waiting_input completed suspended failed cancelled",
		"waiting_input": "queued suspended failed cancelled",
		"suspended":     "queued waiting_input failed cancelled",
		"completed":     "", "failed": "", "cancelled": "", "unknown": "",
	}
	for from, allowed := range edges {
		for to := range edges {
			if (Run{Status: from}).CanTransition(to, "") != slices.Contains(strings.Fields(allowed), to) {
				t.Errorf("unexpected transition decision %s -> %s", from, to)
			}
		}
	}
}

func TestRunPolicy(t *testing.T) {
	if (Run{Status: "queued"}).CanTransition("failed", "trigger_denied") {
		t.Fatal("a denied trigger cannot be applied to an existing run")
	}
	if !ValidRunStatus("waiting_input") || !RunEnded("completed") || RunEnded("claimed") || ValidRunStatus("unknown") {
		t.Fatal("unexpected run status classification")
	}
	in := StartRunInput{AgentID: "reviewer", Instruction: "请复核正文"}
	if err := in.Normalize(); err != nil || in.Mode != "consult" {
		t.Fatalf("expected default consultation, got %q, %v", in.Mode, err)
	}
	in.Mode = "unknown"
	if in.Normalize() == nil {
		t.Fatal("unknown mode accepted")
	}
}

func TestLimitsRequirePositiveValues(t *testing.T) {
	for _, in := range []LimitsInput{
		{ExpectedRevision: -1, MaxParallel: 1, MaxSeconds: 1},
		{MaxParallel: 0, MaxSeconds: 1},
		{MaxParallel: 1, MaxSeconds: 0},
	} {
		if in.Validate() == nil {
			t.Errorf("invalid limits accepted: %+v", in)
		}
	}
	if err := (LimitsInput{MaxParallel: math.MaxInt32, MaxSeconds: math.MaxInt32}).Validate(); err != nil {
		t.Fatalf("unexpected limit error: %v", err)
	}
}

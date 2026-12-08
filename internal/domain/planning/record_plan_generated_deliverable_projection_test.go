package planning

import (
	"testing"

	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/workitemkit"
)

func TestGeneratedPlanDeliverableGateState(t *testing.T) {
	for _, scenario := range []struct {
		name                string
		status              string
		requirement         string
		outcome             string
		trimmed             bool
		conclusionCompleted bool
		want                string
	}{
		{name: "trimmed despite unfinished child", trimmed: true, want: planningkit.PlanDeliverableGateTrimmed},
		{name: "incomplete optional child", status: "in_progress", want: planningkit.PlanDeliverableGatePending},
		{name: "unconditional evidence fulfilled", status: "done", want: planningkit.PlanDeliverableGateSatisfied},
		{name: "conclusion from prior or different attempt", status: "done", requirement: "passed", want: planningkit.PlanDeliverableGatePending},
		{name: "blocked failure still active", status: "in_progress", requirement: "passed",
			outcome: workitemkit.NodeConclusionFailed, want: planningkit.PlanDeliverableGatePending},
		{name: "accepted neutral conclusion", status: "done", requirement: "not_failed",
			outcome: workitemkit.NodeConclusionNeutral, conclusionCompleted: true, want: planningkit.PlanDeliverableGateSatisfied},
		{name: "neutral cannot satisfy pass requirement", status: "done", requirement: "passed",
			outcome: workitemkit.NodeConclusionNeutral, conclusionCompleted: true, want: planningkit.PlanDeliverableGateUnmet},
		{name: "completed failed verdict", status: "done", requirement: "not_failed",
			outcome: workitemkit.NodeConclusionFailed, conclusionCompleted: true, want: planningkit.PlanDeliverableGateUnmet},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			item := RecordPlanGeneratedDeliverable{StatusCategory: scenario.status, RequireConclusion: scenario.requirement}
			if scenario.outcome != "" {
				item.Conclusion = &planningkit.RecordPlanDeliverableConclusion{Outcome: scenario.outcome}
			}
			if got := generatedPlanDeliverableGateState(item, scenario.trimmed, scenario.conclusionCompleted); got != scenario.want {
				t.Fatalf("gate state = %q, want %q", got, scenario.want)
			}
		})
	}
}

func TestSummarizeGeneratedPlanDeliverables(t *testing.T) {
	row := RecordPlanRow{Kind: "node", GeneratedDeliverables: []RecordPlanGeneratedDeliverable{
		{GateState: planningkit.PlanDeliverableGateSatisfied, RequireCompletion: true},
		{GateState: planningkit.PlanDeliverableGateSatisfied},
		{GateState: planningkit.PlanDeliverableGatePending},
		{GateState: planningkit.PlanDeliverableGatePending, RequireCompletion: true},
		{GateState: planningkit.PlanDeliverableGateUnmet, RequireCompletion: true},
		{GateState: planningkit.PlanDeliverableGateTrimmed, RequireCompletion: true},
	}}
	summarizeGeneratedPlanDeliverables(&row)
	if *row.ElementsTotal != 6 || *row.ElementsSatisfied != 2 || *row.ElementsBlocking != 2 {
		t.Fatalf("total=%d, satisfied=%d, blocking=%d", *row.ElementsTotal, *row.ElementsSatisfied, *row.ElementsBlocking)
	}
}

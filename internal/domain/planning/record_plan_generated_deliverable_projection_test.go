package planning

import (
	"testing"

	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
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
		{name: "trimmed despite unfinished child", trimmed: true, want: planningcontract.PlanDeliverableGateTrimmed},
		{name: "incomplete optional child", status: "in_progress", want: planningcontract.PlanDeliverableGatePending},
		{name: "unconditional evidence fulfilled", status: "done", want: planningcontract.PlanDeliverableGateSatisfied},
		{name: "conclusion from prior or different attempt", status: "done", requirement: "passed", want: planningcontract.PlanDeliverableGatePending},
		{name: "blocked failure still active", status: "in_progress", requirement: "passed",
			outcome: workitemcontract.NodeConclusionFailed, want: planningcontract.PlanDeliverableGatePending},
		{name: "accepted neutral conclusion", status: "done", requirement: "not_failed",
			outcome: workitemcontract.NodeConclusionNeutral, conclusionCompleted: true, want: planningcontract.PlanDeliverableGateSatisfied},
		{name: "neutral cannot satisfy pass requirement", status: "done", requirement: "passed",
			outcome: workitemcontract.NodeConclusionNeutral, conclusionCompleted: true, want: planningcontract.PlanDeliverableGateUnmet},
		{name: "completed failed verdict", status: "done", requirement: "not_failed",
			outcome: workitemcontract.NodeConclusionFailed, conclusionCompleted: true, want: planningcontract.PlanDeliverableGateUnmet},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			item := RecordPlanGeneratedDeliverable{StatusCategory: scenario.status, RequireConclusion: scenario.requirement}
			if scenario.outcome != "" {
				item.Conclusion = &planningcontract.RecordPlanDeliverableConclusion{Outcome: scenario.outcome}
			}
			if got := generatedPlanDeliverableGateState(item, scenario.trimmed, scenario.conclusionCompleted); got != scenario.want {
				t.Fatalf("gate state = %q, want %q", got, scenario.want)
			}
		})
	}
}

func TestSummarizeGeneratedPlanDeliverables(t *testing.T) {
	row := RecordPlanRow{Kind: "node", GeneratedDeliverables: []RecordPlanGeneratedDeliverable{
		{GateState: planningcontract.PlanDeliverableGateSatisfied, RequireCompletion: true},
		{GateState: planningcontract.PlanDeliverableGateSatisfied},
		{GateState: planningcontract.PlanDeliverableGatePending},
		{GateState: planningcontract.PlanDeliverableGatePending, RequireCompletion: true},
		{GateState: planningcontract.PlanDeliverableGateUnmet, RequireCompletion: true},
		{GateState: planningcontract.PlanDeliverableGateTrimmed, RequireCompletion: true},
	}}
	summarizeGeneratedPlanDeliverables(&row)
	if *row.ElementsTotal != 6 || *row.ElementsSatisfied != 2 || *row.ElementsBlocking != 2 {
		t.Fatalf("total=%d, satisfied=%d, blocking=%d", *row.ElementsTotal, *row.ElementsSatisfied, *row.ElementsBlocking)
	}
}

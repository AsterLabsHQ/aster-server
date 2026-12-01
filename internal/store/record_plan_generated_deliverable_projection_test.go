package store

import "testing"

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
		{name: "trimmed despite unfinished child", trimmed: true, want: PlanDeliverableGateTrimmed},
		{name: "incomplete optional child", status: "in_progress", want: PlanDeliverableGatePending},
		{name: "unconditional evidence fulfilled", status: "done", want: PlanDeliverableGateSatisfied},
		{name: "conclusion from prior or different attempt", status: "done", requirement: PlanDeliverableConclusionPassed, want: PlanDeliverableGatePending},
		{name: "blocked failure still active", status: "in_progress", requirement: PlanDeliverableConclusionPassed,
			outcome: NodeConclusionFailed, want: PlanDeliverableGatePending},
		{name: "accepted neutral conclusion", status: "done", requirement: PlanDeliverableConclusionNotFailed,
			outcome: NodeConclusionNeutral, conclusionCompleted: true, want: PlanDeliverableGateSatisfied},
		{name: "neutral cannot satisfy pass requirement", status: "done", requirement: PlanDeliverableConclusionPassed,
			outcome: NodeConclusionNeutral, conclusionCompleted: true, want: PlanDeliverableGateUnmet},
		{name: "completed failed verdict", status: "done", requirement: PlanDeliverableConclusionNotFailed,
			outcome: NodeConclusionFailed, conclusionCompleted: true, want: PlanDeliverableGateUnmet},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			item := RecordPlanGeneratedDeliverable{StatusCategory: scenario.status, RequireConclusion: scenario.requirement}
			if scenario.outcome != "" {
				item.Conclusion = &RecordPlanDeliverableConclusion{Outcome: scenario.outcome}
			}
			if got := generatedPlanDeliverableGateState(item, scenario.trimmed, scenario.conclusionCompleted); got != scenario.want {
				t.Fatalf("gate state = %q, want %q", got, scenario.want)
			}
		})
	}
}

func TestSummarizeGeneratedPlanDeliverables(t *testing.T) {
	row := RecordPlanRow{Kind: "node", GeneratedDeliverables: []RecordPlanGeneratedDeliverable{
		{GateState: PlanDeliverableGateSatisfied, RequireCompletion: true},
		{GateState: PlanDeliverableGateSatisfied},
		{GateState: PlanDeliverableGatePending},
		{GateState: PlanDeliverableGatePending, RequireCompletion: true},
		{GateState: PlanDeliverableGateUnmet, RequireCompletion: true},
		{GateState: PlanDeliverableGateTrimmed, RequireCompletion: true},
	}}
	summarizeGeneratedPlanDeliverables(&row)
	if *row.ElementsTotal != 6 || *row.ElementsSatisfied != 2 || *row.ElementsBlocking != 2 {
		t.Fatalf("total=%d, satisfied=%d, blocking=%d", *row.ElementsTotal, *row.ElementsSatisfied, *row.ElementsBlocking)
	}
}

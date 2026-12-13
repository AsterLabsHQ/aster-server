package planning

import (
	"testing"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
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
		{name: "trimmed despite unfinished child", trimmed: true, want: planningmodel.PlanDeliverableGateTrimmed},
		{name: "incomplete optional child", status: "in_progress", want: planningmodel.PlanDeliverableGatePending},
		{name: "unconditional evidence fulfilled", status: "done", want: planningmodel.PlanDeliverableGateSatisfied},
		{name: "conclusion from prior or different attempt", status: "done", requirement: "passed", want: planningmodel.PlanDeliverableGatePending},
		{name: "blocked failure still active", status: "in_progress", requirement: "passed",
			outcome: workitemmodel.NodeConclusionFailed, want: planningmodel.PlanDeliverableGatePending},
		{name: "accepted neutral conclusion", status: "done", requirement: "not_failed",
			outcome: workitemmodel.NodeConclusionNeutral, conclusionCompleted: true, want: planningmodel.PlanDeliverableGateSatisfied},
		{name: "neutral cannot satisfy pass requirement", status: "done", requirement: "passed",
			outcome: workitemmodel.NodeConclusionNeutral, conclusionCompleted: true, want: planningmodel.PlanDeliverableGateUnmet},
		{name: "completed failed verdict", status: "done", requirement: "not_failed",
			outcome: workitemmodel.NodeConclusionFailed, conclusionCompleted: true, want: planningmodel.PlanDeliverableGateUnmet},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			item := planningbiz.RecordPlanGeneratedDeliverable{StatusCategory: scenario.status, RequireConclusion: scenario.requirement}
			if scenario.outcome != "" {
				item.Conclusion = &planningmodel.RecordPlanDeliverableConclusion{Outcome: scenario.outcome}
			}
			if got := generatedPlanDeliverableGateState(item, scenario.trimmed, scenario.conclusionCompleted); got != scenario.want {
				t.Fatalf("gate state = %q, want %q", got, scenario.want)
			}
		})
	}
}

func TestSummarizeGeneratedPlanDeliverables(t *testing.T) {
	row := planningbiz.RecordPlanRow{Kind: "node", GeneratedDeliverables: []planningbiz.RecordPlanGeneratedDeliverable{
		{GateState: planningmodel.PlanDeliverableGateSatisfied, RequireCompletion: true},
		{GateState: planningmodel.PlanDeliverableGateSatisfied},
		{GateState: planningmodel.PlanDeliverableGatePending},
		{GateState: planningmodel.PlanDeliverableGatePending, RequireCompletion: true},
		{GateState: planningmodel.PlanDeliverableGateUnmet, RequireCompletion: true},
		{GateState: planningmodel.PlanDeliverableGateTrimmed, RequireCompletion: true},
	}}
	summarizeGeneratedPlanDeliverables(&row)
	if *row.ElementsTotal != 6 || *row.ElementsSatisfied != 2 || *row.ElementsBlocking != 2 {
		t.Fatalf("total=%d, satisfied=%d, blocking=%d", *row.ElementsTotal, *row.ElementsSatisfied, *row.ElementsBlocking)
	}
}

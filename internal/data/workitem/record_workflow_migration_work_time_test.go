package workitem

import (
	"errors"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestRecordWorkflowMigrationRequiresWorkTimeForNewCompletion(t *testing.T) {
	now := time.Unix(1, 0).UTC()
	const nodeID = "intake"
	flow := func(requireWorkTime bool) recordFlowSnapshot {
		node := configmodel.ProjectWorkflowNode{ID: nodeID, Completion: "any", AssigneeMode: nodeAssigneeModeRoleLinked, RequireActualWorkTime: requireWorkTime}
		return recordFlowSnapshot{NodeFlow: &configmodel.ProjectNodeFlow{StartNodeID: nodeID, Nodes: []configmodel.ProjectWorkflowNode{node}}}
	}
	_, _, err := planRecordWorkflowMigrationNodes(nil, recordNodeState{}, flow(true), nil, nil, []string{nodeID}, now)
	var problem *errs.Error
	if !errors.As(err, &problem) || problem.Code != workitemmodel.RecordNodeWorkTimeRequiredCode || problem.Status != 409 {
		t.Fatalf("explicit completion of a new time-guarded node returned %v", err)
	}

	for _, test := range []struct {
		name             string
		previous, target bool
		state            string
		disposition      string
	}{
		{"new requirement reopens completed node", false, true, nodeActive, migratedNodeRestarted},
		{"existing requirement carries completed node", true, true, nodeCompleted, migratedNodeCarried},
		{"removed requirement carries completed node", true, false, nodeCompleted, migratedNodeCarried},
		{"unchanged optional node carries completion", false, false, nodeCompleted, migratedNodeCarried},
	} {
		t.Run(test.name, func(t *testing.T) {
			previous, target := flow(test.previous), flow(test.target)
			var state recordNodeState
			index := state.OpenAttempt(nodeID, nodeCompleted, now)
			state.Attempts[index].ClosedAt = &now
			next, _, err := planRecordWorkflowMigrationNodes(&previous, state, target, nil, nil, nil, now.Add(time.Second))
			if err != nil {
				t.Fatal(err)
			}
			current, exists := next.CurrentAttempts()[nodeID]
			if !exists || next.Attempts[current].State != test.state || next.Attempts[current].MigrationDisposition != test.disposition {
				t.Fatalf("unexpected current attempt after migration: %+v", next.Attempts)
			}
		})
	}
}

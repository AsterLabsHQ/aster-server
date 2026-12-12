package workitem

import (
	"testing"

	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/kernel/events"
)

func TestFollowerWorkflowMigrationActivity(t *testing.T) {
	const itemID = "0195949c-3456-7abb-b189-5bc3a63c8bd6"
	carried := workitemcontract.RecordWorkflowMigrationNodeChange{TargetNodeID: "carried", State: nodeCompleted, Disposition: workitemcontract.MigratedNodeCarried}
	restarted := workitemcontract.RecordWorkflowMigrationNodeChange{TargetNodeID: "restarted", State: nodeActive, Disposition: workitemcontract.MigratedNodeRestarted}
	confirmed := workitemcontract.RecordWorkflowMigrationNodeChange{TargetNodeID: "new-review", State: nodeCompleted, Disposition: migratedNodeComplete}
	confirmedAlso := workitemcontract.RecordWorkflowMigrationNodeChange{TargetNodeID: "new-approval", State: nodeCompleted, Disposition: migratedNodeComplete}
	for _, test := range []struct {
		name    string
		status  string
		changes []workitemcontract.RecordWorkflowMigrationNodeChange
		send    bool
		nodeID  string
	}{
		{name: "flow only", status: "active"},
		{name: "carried completion or restart", status: "active", changes: []workitemcontract.RecordWorkflowMigrationNodeChange{carried, restarted}},
		{name: "status change", status: "done", changes: []workitemcontract.RecordWorkflowMigrationNodeChange{carried}, send: true},
		{name: "new completion", status: "active", changes: []workitemcontract.RecordWorkflowMigrationNodeChange{carried, confirmed}, send: true, nodeID: "new-review"},
		{name: "status change with completion", status: "done", changes: []workitemcontract.RecordWorkflowMigrationNodeChange{confirmed}, send: true, nodeID: "new-review"},
		{name: "multiple completions", status: "active", changes: []workitemcontract.RecordWorkflowMigrationNodeChange{confirmed, confirmedAlso}, send: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			source, send := followerEventSource(events.ProjectEvent{
				Type: "work_item.workflow_migrated", Resource: events.ProjectEventResource{Type: "work_item", ID: itemID, Revision: 2},
				Data: map[string]any{"previousStatus": "active", "status": test.status, "nodeChanges": test.changes},
			})
			if send != test.send || source.nodeID != test.nodeID || source.recordID != itemID {
				t.Fatalf("migration selected %+v and send=%t, want node %q and send=%t", source, send, test.nodeID, test.send)
			}
		})
	}
}

package workitem

import (
	"testing"

	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/workitemkit"
)

func TestFollowerWorkflowMigrationActivity(t *testing.T) {
	const itemID = "0195949c-3456-7abb-b189-5bc3a63c8bd6"
	carried := workitemkit.RecordWorkflowMigrationNodeChange{TargetNodeID: "carried", State: nodeCompleted, Disposition: workitemkit.MigratedNodeCarried}
	restarted := workitemkit.RecordWorkflowMigrationNodeChange{TargetNodeID: "restarted", State: nodeActive, Disposition: workitemkit.MigratedNodeRestarted}
	confirmed := workitemkit.RecordWorkflowMigrationNodeChange{TargetNodeID: "new-review", State: nodeCompleted, Disposition: migratedNodeComplete}
	confirmedAlso := workitemkit.RecordWorkflowMigrationNodeChange{TargetNodeID: "new-approval", State: nodeCompleted, Disposition: migratedNodeComplete}
	for _, test := range []struct {
		name    string
		status  string
		changes []workitemkit.RecordWorkflowMigrationNodeChange
		send    bool
		nodeID  string
	}{
		{name: "flow only", status: "active"},
		{name: "carried completion or restart", status: "active", changes: []workitemkit.RecordWorkflowMigrationNodeChange{carried, restarted}},
		{name: "status change", status: "done", changes: []workitemkit.RecordWorkflowMigrationNodeChange{carried}, send: true},
		{name: "new completion", status: "active", changes: []workitemkit.RecordWorkflowMigrationNodeChange{carried, confirmed}, send: true, nodeID: "new-review"},
		{name: "status change with completion", status: "done", changes: []workitemkit.RecordWorkflowMigrationNodeChange{confirmed}, send: true, nodeID: "new-review"},
		{name: "multiple completions", status: "active", changes: []workitemkit.RecordWorkflowMigrationNodeChange{confirmed, confirmedAlso}, send: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			source, send := followerEventSource(eventkit.ProjectEvent{
				Type: "work_item.workflow_migrated", Resource: eventkit.ProjectEventResource{Type: "work_item", ID: itemID, Revision: 2},
				Data: map[string]any{"previousStatus": "active", "status": test.status, "nodeChanges": test.changes},
			})
			if send != test.send || source.nodeID != test.nodeID || source.recordID != itemID {
				t.Fatalf("migration selected %+v and send=%t, want node %q and send=%t", source, send, test.nodeID, test.send)
			}
		})
	}
}

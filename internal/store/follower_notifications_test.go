package store

import (
	"testing"

	"ones.local/backend/internal/workitemkit"
)

func TestFollowerWorkflowMigrationActivity(t *testing.T) {
	const itemID = "0195949c-3456-7abb-b189-5bc3a63c8bd6"
	carried := RecordWorkflowMigrationNodeChange{TargetNodeID: "carried", State: nodeCompleted, Disposition: workitemkit.MigratedNodeCarried}
	restarted := RecordWorkflowMigrationNodeChange{TargetNodeID: "restarted", State: nodeActive, Disposition: workitemkit.MigratedNodeRestarted}
	confirmed := RecordWorkflowMigrationNodeChange{TargetNodeID: "new-review", State: nodeCompleted, Disposition: migratedNodeComplete}
	confirmedAlso := RecordWorkflowMigrationNodeChange{TargetNodeID: "new-approval", State: nodeCompleted, Disposition: migratedNodeComplete}
	for _, test := range []struct {
		name    string
		status  string
		changes []RecordWorkflowMigrationNodeChange
		send    bool
		nodeID  string
	}{
		{name: "flow only", status: "active"},
		{name: "carried completion or restart", status: "active", changes: []RecordWorkflowMigrationNodeChange{carried, restarted}},
		{name: "status change", status: "done", changes: []RecordWorkflowMigrationNodeChange{carried}, send: true},
		{name: "new completion", status: "active", changes: []RecordWorkflowMigrationNodeChange{carried, confirmed}, send: true, nodeID: "new-review"},
		{name: "status change with completion", status: "done", changes: []RecordWorkflowMigrationNodeChange{confirmed}, send: true, nodeID: "new-review"},
		{name: "multiple completions", status: "active", changes: []RecordWorkflowMigrationNodeChange{confirmed, confirmedAlso}, send: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			source, send := followerEventSource(eventEnvelope{
				Type: "work_item.workflow_migrated", Resource: eventResource{Type: "work_item", ID: itemID, Revision: 2},
				Data: map[string]any{"previousStatus": "active", "status": test.status, "nodeChanges": test.changes},
			})
			if send != test.send || source.nodeID != test.nodeID || source.recordID != itemID {
				t.Fatalf("migration selected %+v and send=%t, want node %q and send=%t", source, send, test.nodeID, test.send)
			}
		})
	}
}

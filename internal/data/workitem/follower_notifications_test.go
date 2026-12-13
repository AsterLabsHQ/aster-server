package workitem

import (
	"testing"

	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestFollowerWorkflowMigrationActivity(t *testing.T) {
	const itemID = "0195949c-3456-7abb-b189-5bc3a63c8bd6"
	carried := workitemmodel.RecordWorkflowMigrationNodeChange{TargetNodeID: "carried", State: nodeCompleted, Disposition: workitemmodel.MigratedNodeCarried}
	restarted := workitemmodel.RecordWorkflowMigrationNodeChange{TargetNodeID: "restarted", State: nodeActive, Disposition: workitemmodel.MigratedNodeRestarted}
	confirmed := workitemmodel.RecordWorkflowMigrationNodeChange{TargetNodeID: "new-review", State: nodeCompleted, Disposition: migratedNodeComplete}
	confirmedAlso := workitemmodel.RecordWorkflowMigrationNodeChange{TargetNodeID: "new-approval", State: nodeCompleted, Disposition: migratedNodeComplete}
	for _, test := range []struct {
		name    string
		status  string
		changes []workitemmodel.RecordWorkflowMigrationNodeChange
		send    bool
		nodeID  string
	}{
		{name: "flow only", status: "active"},
		{name: "carried completion or restart", status: "active", changes: []workitemmodel.RecordWorkflowMigrationNodeChange{carried, restarted}},
		{name: "status change", status: "done", changes: []workitemmodel.RecordWorkflowMigrationNodeChange{carried}, send: true},
		{name: "new completion", status: "active", changes: []workitemmodel.RecordWorkflowMigrationNodeChange{carried, confirmed}, send: true, nodeID: "new-review"},
		{name: "status change with completion", status: "done", changes: []workitemmodel.RecordWorkflowMigrationNodeChange{confirmed}, send: true, nodeID: "new-review"},
		{name: "multiple completions", status: "active", changes: []workitemmodel.RecordWorkflowMigrationNodeChange{confirmed, confirmedAlso}, send: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			source, send := followerEventSource(eventmodel.ProjectEvent{
				Type: "work_item.workflow_migrated", Resource: eventmodel.ProjectEventResource{Type: "work_item", ID: itemID, Revision: 2},
				Data: map[string]any{"previousStatus": "active", "status": test.status, "nodeChanges": test.changes},
			})
			if send != test.send || source.nodeID != test.nodeID || source.recordID != itemID {
				t.Fatalf("migration selected %+v and send=%t, want node %q and send=%t", source, send, test.nodeID, test.send)
			}
		})
	}
}

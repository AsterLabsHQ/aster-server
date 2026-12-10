package store

import (
	"database/sql"
	"testing"

	"ones.local/backend/internal/planningkit"
)

func TestNodeStartEventProofRequiresExactActivation(t *testing.T) {
	tx := &sql.Tx{}
	proof := planningkit.NodeStartEventProof{
		Tx:         tx,
		TenantID:   "tenant",
		ProjectID:  "project",
		RecordID:   "record",
		Revision:   7,
		WorkflowID: "workflow",
		NodeID:     "build",
		Attempt:    3,
	}
	ctx := planningkit.WithNodeStartEventProof(t.Context(), proof)
	resource := eventResource{Type: "work_item", ID: "record", Revision: 7}
	body := map[string]any{"workflowId": "workflow", "nodeId": "build", "attempt": 3}
	actor := Principal{TenantID: "tenant"}
	base := eventActor{Kind: "member"}
	const activation = "work_item.node_activated"
	got, requestID, err := nodeStartEventAttribution(ctx, tx, actor, "project", activation, resource, body, base, "")
	if err != nil || got.Kind != "system" || requestID != planningkit.CrossProjectNodeStartActorID {
		t.Fatalf("exact activation attribution = %#v, %q, %v", got, requestID, err)
	}
	for _, test := range []struct {
		name     string
		tx       *sql.Tx
		actor    Principal
		project  string
		event    string
		resource eventResource
		body     any
	}{
		{"transaction", &sql.Tx{}, actor, "project", activation, resource, body},
		{"tenant", tx, Principal{TenantID: "other"}, "project", activation, resource, body},
		{"project", tx, actor, "other", activation, resource, body},
		{"actor", tx, Principal{TenantID: "tenant", MemberID: "member"}, "project", activation, resource, body},
		{"record", tx, actor, "project", activation, eventResource{Type: "work_item", ID: "other", Revision: 7}, body},
		{"revision", tx, actor, "project", activation, eventResource{Type: "work_item", ID: "record", Revision: 8}, body},
		{"mutation", tx, actor, "project", "work_item.node_completed", resource, body},
		{"attempt", tx, actor, "project", activation, resource, map[string]any{"workflowId": "workflow", "nodeId": "build", "attempt": 4}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, _, err := nodeStartEventAttribution(ctx, test.tx, test.actor, test.project, test.event,
				test.resource, test.body, base, ""); err == nil {
				t.Fatal("unrelated event reused the node start proof")
			}
		})
	}
	got, requestID, err = nodeStartEventAttribution(t.Context(), tx, actor, "project", activation,
		resource, body, base, planningkit.CrossProjectNodeStartActorID)
	if err != nil || got != base || requestID != planningkit.CrossProjectNodeStartActorID {
		t.Fatalf("request ID alone changed attribution: %#v, %q, %v", got, requestID, err)
	}
}

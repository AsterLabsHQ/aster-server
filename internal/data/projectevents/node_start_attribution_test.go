package projectevents

import (
	"database/sql"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

func TestNodeStartEventProofRequiresExactActivation(t *testing.T) {
	tx := &sql.Tx{}
	proof := planningtx.NodeStartEventProof{
		Tx:         tx,
		TenantID:   "tenant",
		ProjectID:  "project",
		RecordID:   "record",
		Revision:   7,
		WorkflowID: "workflow",
		NodeID:     "build",
		Attempt:    3,
	}
	ctx := planningtx.WithNodeStartEventProof(t.Context(), proof)
	resource := eventmodel.ProjectEventResource{Type: "work_item", ID: "record", Revision: 7}
	body := map[string]any{"workflowId": "workflow", "nodeId": "build", "attempt": 3}
	actor := workitemmodel.Actor{SystemTenantID: "tenant"}
	member, err := authz.NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	base := eventmodel.ProjectEventActor{Kind: "member"}
	const activation = "work_item.node_activated"
	got, requestID, err := nodeStartAttribution(ctx, tx, actor, "project", activation, resource, body, base, "")
	if err != nil || got.Kind != "system" || requestID != planningmodel.CrossProjectNodeStartActorID {
		t.Fatalf("exact activation attribution = %#v, %q, %v", got, requestID, err)
	}
	for _, test := range []struct {
		name     string
		tx       *sql.Tx
		actor    workitemmodel.Actor
		project  string
		event    string
		resource eventmodel.ProjectEventResource
		body     any
	}{
		{"transaction", &sql.Tx{}, actor, "project", activation, resource, body},
		{"tenant", tx, workitemmodel.Actor{SystemTenantID: "other"}, "project", activation, resource, body},
		{"project", tx, actor, "other", activation, resource, body},
		{"actor", tx, workitemmodel.Actor{Subject: member}, "project", activation, resource, body},
		{"record", tx, actor, "project", activation, eventmodel.ProjectEventResource{Type: "work_item", ID: "other", Revision: 7}, body},
		{"revision", tx, actor, "project", activation, eventmodel.ProjectEventResource{Type: "work_item", ID: "record", Revision: 8}, body},
		{"mutation", tx, actor, "project", "work_item.node_completed", resource, body},
		{"attempt", tx, actor, "project", activation, resource, map[string]any{"workflowId": "workflow", "nodeId": "build", "attempt": 4}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, _, err := nodeStartAttribution(ctx, test.tx, test.actor, test.project, test.event,
				test.resource, test.body, base, ""); err == nil {
				t.Fatal("unrelated event reused the node start proof")
			}
		})
	}
	got, requestID, err = nodeStartAttribution(t.Context(), tx, actor, "project", activation,
		resource, body, base, planningmodel.CrossProjectNodeStartActorID)
	if err != nil || got != base || requestID != planningmodel.CrossProjectNodeStartActorID {
		t.Fatalf("request ID alone changed attribution: %#v, %q, %v", got, requestID, err)
	}
}

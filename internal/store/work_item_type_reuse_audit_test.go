package store

import (
	"database/sql"
	"testing"
)

func TestWorkItemTypeReuseAuditIsScopedToWorkerEvents(t *testing.T) {
	const projectID, reuseID = "target", "019b76da-a800-7afb-8cc7-19e3a0ae7724"
	tx := new(sql.Tx)
	creator := Principal{TenantID: "tenant", MemberID: "creator", RequestID: "work-item-type-reuse:" + reuseID}
	ctx := withWorkItemTypeReuseAudit(t.Context(), tx, creator, projectID, reuseID)
	published := eventResource{Type: "project_config", ID: projectID}
	bindings := eventResource{Type: "project_cross_space_field_bindings", ID: projectID}
	reuse := eventResource{Type: "work_item_type_reuse", ID: reuseID}

	for _, event := range []struct {
		kind     string
		resource eventResource
	}{
		{"project.config_published", published},
		{"project.cross_space_field_bindings_updated", bindings},
		{"project.type_reuse_synced", reuse},
		{"project.type_reuse_blocked", reuse},
	} {
		got, requestID, err := projectEventAttribution(ctx, tx, creator, projectID, event.kind, event.resource, "")
		if err != nil || got != (eventActor{Kind: "system", WorkItemTypeReuseID: reuseID}) || requestID != creator.RequestID {
			t.Fatalf("%s provenance: %+v %q %v", event.kind, got, requestID, err)
		}
	}
	got, requestID, err := projectEventAttribution(t.Context(), tx, creator, projectID, "project.config_published", published, creator.RequestID)
	if err != nil || got != (eventActor{Kind: "member", MemberID: creator.MemberID}) || requestID != creator.RequestID {
		t.Fatalf("request ID alone changed attribution: %+v %q %v", got, requestID, err)
	}

	for _, probe := range []struct {
		name     string
		tx       *sql.Tx
		actor    Principal
		project  string
		kind     string
		resource eventResource
	}{
		{"wrong transaction", new(sql.Tx), creator, projectID, "project.config_published", published},
		{"wrong tenant", tx, Principal{TenantID: "other", MemberID: creator.MemberID}, projectID, "project.config_published", published},
		{"wrong project", tx, creator, "other", "project.config_published", published},
		{"wrong member", tx, Principal{TenantID: creator.TenantID, MemberID: "other"}, projectID, "project.config_published", published},
		{"wrong resource", tx, creator, projectID, "project.type_reuse_blocked", eventResource{Type: "work_item_type_reuse", ID: "other"}},
		{"wrong event", tx, creator, projectID, "project.type_reuse_approved", reuse},
	} {
		t.Run(probe.name, func(t *testing.T) {
			if err := appendEvent(ctx, probe.tx, probe.actor, probe.project, probe.kind, probe.resource, nil); err == nil {
				t.Fatal("out-of-scope provenance reached the event writer")
			}
		})
	}
}

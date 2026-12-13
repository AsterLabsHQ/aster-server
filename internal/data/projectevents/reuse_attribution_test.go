package projectevents

import (
	"database/sql"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	definitiontx "github.com/AsterLabsHQ/aster-server/internal/data/tx/definition"
)

func TestWorkItemTypeReuseAuditIsScopedToWorkerEvents(t *testing.T) {
	const projectID, reuseID = "target", "019b76da-a800-7afb-8cc7-19e3a0ae7724"
	tx := new(sql.Tx)
	member := func(tenant, memberID string) workitemmodel.Actor {
		t.Helper()
		subject, err := authz.NewMemberSubject(tenant, memberID)
		if err != nil {
			t.Fatal(err)
		}
		return workitemmodel.Actor{Subject: subject, RequestID: "work-item-type-reuse:" + reuseID}
	}
	creator := member("tenant", "creator")
	ctx := definitiontx.WithWorkItemTypeReuseAudit(t.Context(), tx, creator.TenantID(), projectID, creator.MemberID(), reuseID)
	published := eventmodel.ProjectEventResource{Type: "project_config", ID: projectID}
	bindings := eventmodel.ProjectEventResource{Type: "project_cross_space_field_bindings", ID: projectID}
	reuse := eventmodel.ProjectEventResource{Type: "work_item_type_reuse", ID: reuseID}

	for _, event := range []struct {
		kind     string
		resource eventmodel.ProjectEventResource
	}{
		{"project.config_published", published},
		{"project.cross_space_field_bindings_updated", bindings},
		{"project.type_reuse_synced", reuse},
		{"project.type_reuse_blocked", reuse},
	} {
		got, err := authorizeAttribution(ctx, tx, creator, projectID, event.kind, event.resource, nil, nil, nil)
		if err != nil || got.Actor != (eventmodel.ProjectEventActor{Kind: "system", WorkItemTypeReuseID: reuseID}) || got.RequestID != creator.RequestID {
			t.Fatalf("%s provenance: %+v %q %v", event.kind, got.Actor, got.RequestID, err)
		}
	}
	got, err := authorizeAttribution(t.Context(), tx, creator, projectID, "project.config_published", published, nil, nil, nil)
	if err != nil || got.Actor != (eventmodel.ProjectEventActor{Kind: "member", MemberID: creator.MemberID()}) || got.RequestID != creator.RequestID {
		t.Fatalf("request ID alone changed attribution: %+v %q %v", got.Actor, got.RequestID, err)
	}

	for _, probe := range []struct {
		name     string
		tx       *sql.Tx
		actor    workitemmodel.Actor
		project  string
		kind     string
		resource eventmodel.ProjectEventResource
	}{
		{"wrong transaction", new(sql.Tx), creator, projectID, "project.config_published", published},
		{"wrong tenant", tx, member("other", creator.MemberID()), projectID, "project.config_published", published},
		{"wrong project", tx, creator, "other", "project.config_published", published},
		{"wrong member", tx, member(creator.TenantID(), "other"), projectID, "project.config_published", published},
		{"wrong resource", tx, creator, projectID, "project.type_reuse_blocked", eventmodel.ProjectEventResource{Type: "work_item_type_reuse", ID: "other"}},
		{"wrong event", tx, creator, projectID, "project.type_reuse_approved", reuse},
	} {
		t.Run(probe.name, func(t *testing.T) {
			if _, err := authorizeAttribution(ctx, probe.tx, probe.actor, probe.project, probe.kind, probe.resource, nil, nil, nil); err == nil {
				t.Fatal("out-of-scope provenance reached the event writer")
			}
		})
	}
}

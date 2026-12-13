package workitem

import (
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestCrossSpaceFieldAuditOnlyAttestsAppliedChangesAndRefills(t *testing.T) {
	tx := &sql.Tx{}
	actor := workitembiz.Actor{SystemTenantID: "tenant"}
	memberSubject, _ := authz.NewMemberSubject("tenant", "member")
	record := ProjectEventResource{Type: "work_item", ID: "receiver", Revision: 5}
	changes := []RecordHistoryChange{{
		Field: "value", FieldID: "mapped", Before: json.RawMessage(`"old"`), After: json.RawMessage(`"new"`),
	}}
	audit := crossSpaceFieldAudit{
		tx: tx, tenantID: "tenant", projectID: "target", jobID: "job",
		record: record, changed: []string{"mapped"}, changes: changes,
	}
	details := map[string]any{"titleChanged": false, "fieldIds": []string{"mapped"}}
	if audit.Matches(tx, actor, "target", "work_item.updated", record, details, changes, workitemmodel.AutomationCause{ProjectID: "source", RunID: "other"}) {
		t.Fatal("field sync accepted unrelated causal provenance")
	}
	if !audit.Matches(tx, actor, "target", "work_item.updated", record, details, changes, workitemmodel.AutomationCause{}) {
		t.Fatal("receipt rejected the exact persisted field event")
	}
	for _, test := range []struct {
		name      string
		tx        *sql.Tx
		actor     workitembiz.Actor
		projectID string
		eventType string
		record    ProjectEventResource
		details   any
		changes   []RecordHistoryChange
	}{
		{"transaction", &sql.Tx{}, actor, "target", "work_item.updated", record, details, changes},
		{"member", tx, workitembiz.Actor{Subject: memberSubject}, "target", "work_item.updated", record, details, changes},
		{"tenant", tx, workitembiz.Actor{SystemTenantID: "other"}, "target", "work_item.updated", record, details, changes},
		{"project", tx, actor, "source", "work_item.updated", record, details, changes},
		{"event", tx, actor, "target", "work_item.status_changed", record, details, changes},
		{"revision", tx, actor, "target", "work_item.updated", ProjectEventResource{Type: "work_item", ID: record.ID, Revision: 6}, details, changes},
		{"title", tx, actor, "target", "work_item.updated", record, map[string]any{"titleChanged": true, "fieldIds": []string{"mapped"}}, changes},
		{"field", tx, actor, "target", "work_item.updated", record, map[string]any{"titleChanged": false, "fieldIds": []string{"private"}}, changes},
		{"value", tx, actor, "target", "work_item.updated", record, details, []RecordHistoryChange{
			{Field: "value", FieldID: "mapped", Before: json.RawMessage(`"old"`), After: json.RawMessage(`"modified"`)},
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if audit.Matches(test.tx, test.actor, test.projectID, test.eventType, test.record, test.details, test.changes, workitemmodel.AutomationCause{}) {
				t.Fatal("receipt attested a different event")
			}
		})
	}
	refill := workitemmodel.RecordNodeAssigneesChangedData("flow", "build", nil, []string{"owner"})
	if audit.Matches(tx, actor, "target", recordNodeAssigneesEvent, record, refill, nil, workitemmodel.AutomationCause{}) {
		t.Fatal("receipt attested a roster before it was persisted")
	}
	audit.refill = &crossSpaceAssigneeRefill{nodeID: "build", workflowID: "flow", revision: record.Revision, memberIDs: []string{"owner"}}
	if !audit.Matches(tx, actor, "target", recordNodeAssigneesEvent, record, refill, nil, workitemmodel.AutomationCause{}) {
		t.Fatal("receipt rejected the exact persisted roster")
	}
	refill["memberIds"] = []string{"other"}
	if audit.Matches(tx, actor, "target", recordNodeAssigneesEvent, record, refill, nil, workitemmodel.AutomationCause{}) {
		t.Fatal("receipt attested an unapproved roster")
	}
}

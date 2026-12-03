package store

import (
	"database/sql"
	"encoding/json"
	"testing"
)

func TestCrossSpaceFieldAuditOnlyAttestsAppliedChangesAndRefills(t *testing.T) {
	tx := &sql.Tx{}
	actor := Principal{TenantID: "tenant"}
	record := eventResource{Type: "work_item", ID: "receiver", Revision: 5}
	changes := []RecordHistoryChange{{
		Field: "value", FieldID: "mapped", Before: json.RawMessage(`"old"`), After: json.RawMessage(`"new"`),
	}}
	audit := crossSpaceFieldAudit{
		tx: tx, tenantID: "tenant", projectID: "target", jobID: "job",
		record: record, changed: []string{"mapped"}, changes: changes,
	}
	details := map[string]any{"titleChanged": false, "fieldIds": []string{"mapped"}}
	if audit.matches(tx, actor, "target", "work_item.updated", record, details, changes, automationCause{ProjectID: "source", RunID: "other"}) {
		t.Fatal("field sync accepted unrelated causal provenance")
	}
	if !audit.matches(tx, actor, "target", "work_item.updated", record, details, changes, automationCause{}) {
		t.Fatal("receipt rejected the exact persisted field event")
	}
	for _, test := range []struct {
		name      string
		tx        *sql.Tx
		actor     Principal
		projectID string
		eventType string
		record    eventResource
		details   any
		changes   []RecordHistoryChange
	}{
		{"transaction", &sql.Tx{}, actor, "target", "work_item.updated", record, details, changes},
		{"member", tx, Principal{TenantID: "tenant", MemberID: "member"}, "target", "work_item.updated", record, details, changes},
		{"tenant", tx, Principal{TenantID: "other"}, "target", "work_item.updated", record, details, changes},
		{"project", tx, actor, "source", "work_item.updated", record, details, changes},
		{"event", tx, actor, "target", "work_item.status_changed", record, details, changes},
		{"revision", tx, actor, "target", "work_item.updated", eventResource{Type: "work_item", ID: record.ID, Revision: 6}, details, changes},
		{"title", tx, actor, "target", "work_item.updated", record, map[string]any{"titleChanged": true, "fieldIds": []string{"mapped"}}, changes},
		{"field", tx, actor, "target", "work_item.updated", record, map[string]any{"titleChanged": false, "fieldIds": []string{"private"}}, changes},
		{"value", tx, actor, "target", "work_item.updated", record, details, []RecordHistoryChange{
			{Field: "value", FieldID: "mapped", Before: json.RawMessage(`"old"`), After: json.RawMessage(`"modified"`)},
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if audit.matches(test.tx, test.actor, test.projectID, test.eventType, test.record, test.details, test.changes, automationCause{}) {
				t.Fatal("receipt attested a different event")
			}
		})
	}
	refill := recordNodeAssigneesChangedData("flow", "build", nil, []string{"owner"})
	if audit.matches(tx, actor, "target", recordNodeAssigneesChangedEvent, record, refill, nil, automationCause{}) {
		t.Fatal("receipt attested a roster before it was persisted")
	}
	audit.refill = &crossSpaceAssigneeRefill{nodeID: "build", workflowID: "flow", revision: record.Revision, memberIDs: []string{"owner"}}
	if !audit.matches(tx, actor, "target", recordNodeAssigneesChangedEvent, record, refill, nil, automationCause{}) {
		t.Fatal("receipt rejected the exact persisted roster")
	}
	refill["memberIds"] = []string{"other"}
	if audit.matches(tx, actor, "target", recordNodeAssigneesChangedEvent, record, refill, nil, automationCause{}) {
		t.Fatal("receipt attested an unapproved roster")
	}
}

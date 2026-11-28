package store

import (
	"database/sql"
	"encoding/json"
	"testing"
)

func TestCrossSpaceSyncMapValue(t *testing.T) {
	sourceChoices := []Option{{ID: "old-a"}, {ID: "old-b"}, {ID: "old-c"}, {ID: "new-ungranted"}}
	targetChoices := []Option{{ID: "x"}, {ID: "y"}}
	mapping := map[string]string{"old-a": "x", "old-b": "x", "old-c": "y"}
	for _, test := range []struct {
		name, kind, raw, want, code string
		required                    bool
	}{
		{name: "exact number", kind: "number", raw: `9007199254740993`, want: `9007199254740993`},
		{name: "false boolean", kind: "boolean", raw: `false`, want: `false`},
		{name: "percentage", kind: "percentage", raw: `66.125`, want: `66.125`},
		{name: "url", kind: "url", raw: `"https://example.com/path"`, want: `"https://example.com/path"`},
		{name: "proven removal clears optional destination", kind: "text", want: `null`},
		{name: "clear required destination rejected", kind: "text", raw: `null`, required: true, code: "target_value_unavailable"},
		{name: "single choice mapped", kind: "select", raw: `"old-a"`, want: `"x"`},
		{name: "multi choice deduplicated in source order", kind: "multi_select", raw: `["old-c","old-a","old-b"]`, want: `["y","x"]`},
		{name: "empty choice collection retained", kind: "multi_select", raw: `[]`, want: `[]`},
		{name: "ungranted option skips entire field", kind: "multi_select", raw: `["old-a","new-ungranted"]`, code: "option_not_mapped"},
		{name: "source value validated", kind: "date", raw: `"2025-02-31"`, code: "source_value_unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var raw json.RawMessage
			if test.raw != "" {
				raw = json.RawMessage(test.raw)
			}
			value, code := mapCrossSpaceSyncValue(Field{Kind: test.kind, Options: sourceChoices},
				Field{Kind: test.kind, Required: test.required, Options: targetChoices}, raw, mapping)
			if string(value) != test.want || code != test.code {
				t.Fatalf("mapped value %s / %q, want %s / %q", value, code, test.want, test.code)
			}
		})
	}
}

func TestCrossSpaceSyncAuthority(t *testing.T) {
	tx := &sql.Tx{}
	authority := &crossSpaceSyncAuthority{tx: tx, projectID: "project", recordID: "record", jobID: "job",
		fieldIDs: map[string]bool{"allowed": true}}
	access := recordAccess{tx: tx, actor: Principal{crossSpaceSync: authority}, projectID: "project", writing: true}
	input := recordUpdate{UpdateRecordInput: UpdateRecordInput{Values: map[string]json.RawMessage{"allowed": json.RawMessage(`"public"`)}}}
	if err := authority.requireUpdate(access, "record", input); err != nil {
		t.Fatal(err)
	}
	if err := authority.requireUpdate(access, "other-record", input); err == nil {
		t.Fatal("authority accepted another record")
	}
	withTitle := input
	title := "changed title"
	withTitle.Title = &title
	if err := authority.requireUpdate(access, "record", withTitle); err == nil {
		t.Fatal("authority accepted a title update")
	}
	wrongField := input
	wrongField.Values = map[string]json.RawMessage{"other-field": json.RawMessage(`"public"`)}
	if err := authority.requireUpdate(access, "record", wrongField); err == nil {
		t.Fatal("authority accepted an unmapped field")
	}
	access.tx = &sql.Tx{}
	if err := authority.requireUpdate(access, "record", input); err == nil {
		t.Fatal("authority carried into another transaction")
	}
}

func TestCrossSpaceFlowAuthority(t *testing.T) {
	tx := &sql.Tx{}
	identity := &crossSpaceSyncAuthority{tx: tx, projectID: "project", recordID: "record", jobID: "job",
		transitionFrom: "open", transitionTo: "closed"}
	access := recordAccess{tx: tx, actor: Principal{crossSpaceSync: identity}, projectID: "project", writing: true}
	input := recordUpdate{UpdateRecordInput: UpdateRecordInput{Status: &identity.transitionTo}}
	if err := identity.requireUpdate(access, "record", input); err != nil {
		t.Fatal(err)
	}
	withValues := input
	withValues.Values = map[string]json.RawMessage{"unapproved": json.RawMessage(`"value"`)}
	if err := identity.requireUpdate(access, "record", withValues); err == nil {
		t.Fatal("transition authority accepted field changes")
	}
	withForm := input
	withForm.TransitionValues = map[string]json.RawMessage{}
	if err := identity.requireUpdate(access, "record", withForm); err == nil {
		t.Fatal("transition authority accepted form submission")
	}
	wrongStatus := input
	wrongStatus.Status = &identity.transitionFrom
	if err := identity.requireUpdate(access, "record", wrongStatus); err == nil {
		t.Fatal("transition authority accepted another status")
	}
}

func TestCrossSpaceAssigneeRefillAuditAuthority(t *testing.T) {
	authority := crossSpaceSyncAuthority{fieldIDs: map[string]bool{"extended": true}}
	resource := eventResource{Revision: 7}
	details := map[string]any{"nodeId": "build", "workflowId": "delivery", "previousMemberIds": []string{}, "memberIds": []string{"owner"}}
	if authority.permitsAssigneeRefill(resource, details, nil) {
		t.Fatal("field authority accepted a node event before refilling a roster")
	}
	authority.assigneeRefill = &crossSpaceAssigneeRefill{nodeID: "build", workflowID: "delivery", revision: 7, memberIDs: []string{"owner"}}
	if !authority.permitsAssigneeRefill(resource, details, nil) {
		t.Fatal("refill authority rejected the actual roster audit")
	}
	for field, forged := range map[string]any{
		"nodeId": "ship", "workflowId": "different", "previousMemberIds": []string{"owner"}, "memberIds": []string{"someone-else"},
	} {
		original := details[field]
		details[field] = forged
		if authority.permitsAssigneeRefill(resource, details, nil) {
			t.Errorf("refill authority accepted a different %s", field)
		}
		details[field] = original
	}
	if authority.permitsAssigneeRefill(eventResource{Revision: 8}, details, nil) {
		t.Error("refill authority accepted a different record revision")
	}
	if authority.permitsAssigneeRefill(resource, details, []RecordHistoryChange{{Field: "value", FieldID: "extended"}}) {
		t.Error("refill authority accepted attached private field changes")
	}
	authority.transitionTo = "done"
	if authority.permitsAssigneeRefill(resource, details, nil) {
		t.Error("a status job could authorize a derived roster audit")
	}
}

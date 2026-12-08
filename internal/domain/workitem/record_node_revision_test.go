package workitem

import (
	"encoding/json"
	"testing"
)

func TestRecordNodeRevisionDigestBindsExactCoordinates(t *testing.T) {
	seed := recordNodeRevisionFacts{
		recordNodeRevisionKey: recordNodeRevisionKey{NodeID: "intake", Attempt: 3, Purpose: recordNodeActionRevision},
		typeID:                "task", workflow: "delivery", migration: "first-visit", lifecycle: "unarchived", phase: "active",
		action: "current-attempt-stamp", ownOpinion: "my-opinion-stamp", configRevision: 9,
		fields: json.RawMessage(`[["estimate",7]]`), roster: json.RawMessage(`[]`),
	}
	stamp := func(facts recordNodeRevisionFacts, tenant, project, record, actor string) RecordNodeRevision {
		t.Helper()
		revision, err := facts.revision(tenant, project, record, actor)
		if err != nil || !revision.Valid() {
			t.Fatalf("invalid scoped revision: %v %s", err, revision)
		}
		return revision
	}
	const tenant, project, record, actor = "tenant", "project", "record", "member"
	original := stamp(seed, tenant, project, record, actor)
	facts := []struct {
		name   string
		change func(*recordNodeRevisionFacts)
	}{
		{"node", func(value *recordNodeRevisionFacts) { value.NodeID = "ship" }},
		{"round", func(value *recordNodeRevisionFacts) { value.Attempt++ }},
		{"role", func(value *recordNodeRevisionFacts) { value.RoleID = "qa" }},
		{"purpose", func(value *recordNodeRevisionFacts) { value.Purpose = recordNodeAssigneeRevision }},
		{"work item type", func(value *recordNodeRevisionFacts) { value.typeID = "other" }},
		{"workflow", func(value *recordNodeRevisionFacts) { value.workflow = "other" }},
		{"published pin", func(value *recordNodeRevisionFacts) { value.configRevision++ }},
		{"return to the same workflow publish", func(value *recordNodeRevisionFacts) { value.migration = "second-visit" }},
		{"public lifecycle ABA", func(value *recordNodeRevisionFacts) { value.lifecycle = "restored" }},
		{"active phase", func(value *recordNodeRevisionFacts) { value.phase = "completed" }},
		{"shared vote ledger", func(value *recordNodeRevisionFacts) { value.action = "another-visible-round-stamp" }},
		{"own opinion ABA", func(value *recordNodeRevisionFacts) { value.ownOpinion = "next-opinion-stamp" }},
		{"admitted form field ABA", func(value *recordNodeRevisionFacts) { value.fields = json.RawMessage(`[["estimate",9]]`) }},
	}
	for _, test := range facts {
		t.Run(test.name, func(t *testing.T) {
			changed := seed
			test.change(&changed)
			if got := stamp(changed, tenant, project, record, actor); got == original {
				t.Fatal("changed coordinate produced the initial revision")
			}
		})
	}
	for _, changed := range [][4]string{{"other", project, record, actor}, {tenant, "other", record, actor},
		{tenant, project, "other", actor}, {tenant, project, record, "other"}} {
		if got := stamp(seed, changed[0], changed[1], changed[2], changed[3]); got == original {
			t.Fatal("another tenant/project/record/member reused the original revision")
		}
	}
}

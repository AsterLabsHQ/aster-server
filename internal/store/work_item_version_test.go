package store

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWorkItemRevisionBindsSubjectAndVisibleCoordinates(t *testing.T) {
	access := recordAccess{actor: Principal{TenantID: "tenant", MemberID: "member"}, projectID: "project"}
	facts := workItemRevisionFacts{
		recordID: "record", headerGeneration: 2,
		fields:             json.RawMessage(`[["editable", 3], ["unset", 0]]`),
		assigneeGeneration: 2, roles: json.RawMessage(`[["lead",3]]`),
	}
	stamp := func(access recordAccess, facts workItemRevisionFacts) WorkItemRevision {
		t.Helper()
		revision, err := facts.revision(access)
		if err != nil || !revision.Valid() {
			t.Fatalf("invalid record precondition %q: %v", revision, err)
		}
		return revision
	}
	original := stamp(access, facts)
	if original != stamp(access, facts) {
		t.Fatal("equal authorized facts produced different tokens")
	}
	for _, change := range []struct {
		name  string
		cause func(*recordAccess, *workItemRevisionFacts)
	}{
		{"different tenant", func(scope *recordAccess, _ *workItemRevisionFacts) { scope.actor.TenantID = "other" }},
		{"different project", func(scope *recordAccess, _ *workItemRevisionFacts) { scope.projectID = "other" }},
		{"different member", func(scope *recordAccess, _ *workItemRevisionFacts) { scope.actor.MemberID = "other" }},
		{"different installation", func(scope *recordAccess, _ *workItemRevisionFacts) {
			scope.actor.AppID, scope.actor.InstallationID = "app", "installation"
		}},
		{"different work item", func(_ *recordAccess, facts *workItemRevisionFacts) { facts.recordID = "other" }},
		{"visible header generation", func(_ *recordAccess, facts *workItemRevisionFacts) { facts.headerGeneration++ }},
		{"visible field generation including ABA", func(_ *recordAccess, facts *workItemRevisionFacts) {
			facts.fields = json.RawMessage(`[["editable", 5], ["unset", 0]]`)
		}},
		{"field newly visible", func(_ *recordAccess, facts *workItemRevisionFacts) {
			facts.fields = json.RawMessage(`[["editable", 3], ["new", 0], ["unset", 0]]`)
		}},
		{"assignee change", func(_ *recordAccess, facts *workItemRevisionFacts) { facts.assigneeGeneration++ }},
		{"role assignment change", func(_ *recordAccess, facts *workItemRevisionFacts) { facts.roles = json.RawMessage(`[]`) }},
	} {
		t.Run(change.name, func(t *testing.T) {
			scope, changed := access, facts
			change.cause(&scope, &changed)
			if got := stamp(scope, changed); got == original {
				t.Fatal("changed verified scope reused the old token")
			}
		})
	}
	for _, invalid := range []WorkItemRevision{"", "17", WorkItemRevision(strings.ToUpper(string(original))), WorkItemRevision(string(original)[:63])} {
		if invalid.Valid() {
			t.Fatalf("invalid wire token %q was accepted", invalid)
		}
	}
}

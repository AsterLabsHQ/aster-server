package workitem

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

func TestWorkItemRevisionBindsSubjectAndVisibleCoordinates(t *testing.T) {
	member := func(tenant, id string) authz.Subject {
		t.Helper()
		subject, err := authz.NewMemberSubject(tenant, id)
		if err != nil {
			t.Fatal(err)
		}
		return subject
	}
	installation, err := authz.NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	type scope struct {
		actor     workitembiz.Actor
		projectID string
	}
	access := scope{actor: workitembiz.Actor{Subject: member("tenant", "member")}, projectID: "project"}
	facts := workItemRevisionFacts{
		recordID: "record", headerGeneration: 2, sprint: json.RawMessage(`["sprint",[["sprint",1]]]`),
		fields:             json.RawMessage(`[["editable", 3], ["unset", 0]]`),
		assigneeGeneration: 2, roles: json.RawMessage(`[["lead",3]]`),
	}
	stamp := func(access scope, facts workItemRevisionFacts) workitembiz.WorkItemRevision {
		t.Helper()
		revision, err := facts.revision(access.actor, access.projectID)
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
		cause func(*scope, *workItemRevisionFacts)
	}{
		{"different tenant", func(input *scope, _ *workItemRevisionFacts) { input.actor.Subject = member("other", "member") }},
		{"different project", func(input *scope, _ *workItemRevisionFacts) { input.projectID = "other" }},
		{"different member", func(input *scope, _ *workItemRevisionFacts) { input.actor.Subject = member("tenant", "other") }},
		{"different installation", func(input *scope, _ *workItemRevisionFacts) { input.actor.Subject = installation }},
		{"different work item", func(_ *scope, facts *workItemRevisionFacts) { facts.recordID = "other" }},
		{"visible sprint membership including ABA", func(_ *scope, facts *workItemRevisionFacts) {
			facts.sprint = json.RawMessage(`["sprint",[["sprint",3]]]`)
		}},
		{"visible header generation", func(_ *scope, facts *workItemRevisionFacts) { facts.headerGeneration++ }},
		{"visible field generation including ABA", func(_ *scope, facts *workItemRevisionFacts) {
			facts.fields = json.RawMessage(`[["editable", 5], ["unset", 0]]`)
		}},
		{"field newly visible", func(_ *scope, facts *workItemRevisionFacts) {
			facts.fields = json.RawMessage(`[["editable", 3], ["new", 0], ["unset", 0]]`)
		}},
		{"assignee change", func(_ *scope, facts *workItemRevisionFacts) { facts.assigneeGeneration++ }},
		{"role assignment change", func(_ *scope, facts *workItemRevisionFacts) { facts.roles = json.RawMessage(`[]`) }},
	} {
		t.Run(change.name, func(t *testing.T) {
			scope, changed := access, facts
			change.cause(&scope, &changed)
			if got := stamp(scope, changed); got == original {
				t.Fatal("changed verified scope reused the old token")
			}
		})
	}
	for _, invalid := range []workitembiz.WorkItemRevision{"", "17", workitembiz.WorkItemRevision(strings.ToUpper(string(original))), workitembiz.WorkItemRevision(string(original)[:63])} {
		if invalid.Valid() {
			t.Fatalf("invalid wire token %q was accepted", invalid)
		}
	}
}

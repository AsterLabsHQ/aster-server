package projectevents

import (
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestAgentChangeOnlyAdmitsDirectMembers(t *testing.T) {
	member, err := authz.NewMemberSubject("org", "director")
	if err != nil {
		t.Fatal(err)
	}
	app, err := authz.NewInstallationSubject("org", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	assistant, err := authz.NewMemberSubject("org", "assistant")
	if err != nil {
		t.Fatal(err)
	}
	delegated, err := authz.NewAgentDelegatedSubject(assistant, member, "project", "run", 1)
	if err != nil {
		t.Fatal(err)
	}
	actor := eventmodel.ProjectEventActor{Kind: "member", MemberID: "director"}
	event := eventmodel.ProjectEvent{
		TenantID: "org", ProjectID: "project", EventID: "event", Type: eventmodel.RecordAssigneesChangedEvent,
		Resource: eventmodel.ProjectEventResource{Type: "work_item", ID: "shot"}, Actor: actor,
		Data: map[string]any{"previousAssigneeIds": []string{"a", "b"}, "assigneeIds": []string{"b", "c"}},
	}
	input := eventmodel.ProjectEventWrite{}
	change, err := AgentChange(member, input, event)
	if err != nil || change.TriggeredBy != "director" || !slices.Equal(change.Added, []string{"c"}) ||
		!slices.Equal(change.Removed, []string{"a"}) || change.RecordID != "shot" || change.EventID != "event" {
		t.Fatalf("direct change: %+v, %v", change, err)
	}
	for _, tc := range []struct {
		name    string
		subject authz.Subject
		actor   eventmodel.ProjectEventActor
		cause   string
	}{
		{"installation", app, eventmodel.ProjectEventActor{Kind: "application", AppID: "app"}, ""},
		{"automation", member, actor, "rule"},
		{"automation actor", member, eventmodel.ProjectEventActor{Kind: "member", MemberID: "director", AutomationRunID: "rule"}, ""},
		{"cross space", member, eventmodel.ProjectEventActor{Kind: "system", CrossSpaceSyncJobID: "sync"}, ""},
		{"agent run", delegated, eventmodel.ProjectEventActor{Kind: "member", MemberID: "assistant"}, ""},
		{"mismatched attribution", member, eventmodel.ProjectEventActor{Kind: "member", MemberID: "other"}, ""},
	} {
		event.Actor = tc.actor
		input.CausedByAutomationRunID = tc.cause
		change, err := AgentChange(tc.subject, input, event)
		if err != nil || len(change.Added) > 0 || !slices.Equal(change.Removed, []string{"a"}) || change.TriggeredBy != "" {
			t.Errorf("%s must still withdraw: %+v %v", tc.name, change, err)
		}
	}
	event.Actor, event.Type = actor, "work_item.created"
	event.Data = map[string]any{"origin": "import", "importId": "bundle", "assigneeIds": []string{"a"}}
	change, err = AgentChange(member, input, event)
	if err != nil || len(change.Added) > 0 {
		t.Fatalf("import created work: %+v, %v", change, err)
	}
	event.Type = eventmodel.RecordCommentMentionedEvent
	event.Data = workitemmodel.RecordCommentMentionEventData{CommentID: "comment", CommentRevision: 2, MentionMemberIDs: []string{"a"}}
	input.CausedByAutomationRunID = "rule"
	change, err = AgentChange(member, input, event)
	if err != nil || len(change.Added) > 0 {
		t.Fatalf("automated mention created work: %+v, %v", change, err)
	}
	event.Type = eventmodel.RecordAssigneesChangedEvent
	event.Data = map[string][]string{"previousAssigneeIds": {"a", "b"}, "assigneeIds": {"a"}}
	change, err = AgentChange(member, eventmodel.ProjectEventWrite{}, event)
	if err != nil || len(change.Added) != 0 || !slices.Equal(change.Removed, []string{"b"}) {
		t.Fatalf("project member cleanup: %+v, %v", change, err)
	}
	event.Data = map[string]any{"assigneeIds": []string{"b"}}
	if _, err := AgentChange(member, eventmodel.ProjectEventWrite{}, event); err == nil {
		t.Fatal("missing previous assignees would re-trigger existing assignments")
	}
}

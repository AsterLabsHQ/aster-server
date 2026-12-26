package workitem

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

func TestMyWorkReadAuthorization(t *testing.T) {
	member, err := authz.NewMemberSubject("tenant", "reader")
	if err != nil {
		t.Fatal(err)
	}
	app, err := authz.NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	delegated, err := authz.NewDelegatedSubject(app, member)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := authz.NewMemberSubject("tenant", "agent")
	if err != nil {
		t.Fatal(err)
	}
	run, err := authz.NewAgentDelegatedSubject(agent, member, "project", "run", 1)
	if err != nil {
		t.Fatal(err)
	}
	reader := NewProjectReader(nil, nil, nil, nil, nil)
	for _, subject := range []authz.Subject{app, delegated, run, {}} {
		_, err := reader.MyWork(t.Context(), workitemmodel.Actor{Subject: subject}, workitemmodel.MyWorkQuery{Limit: -1})
		if !errs.HasCode(err, "application_operation_forbidden") {
			t.Fatalf("subject %v: %v", subject.Kind(), err)
		}
	}
	page, err := reader.MyWork(t.Context(), workitemmodel.Actor{Subject: member}, workitemmodel.MyWorkQuery{})
	if !errors.Is(err, platformdb.ErrNilDB) || page.Summary != nil {
		t.Fatalf("transaction failure returned %+v, %v", page, err)
	}
}

func TestMyWorkCursor(t *testing.T) {
	subject, err := authz.NewMemberSubject("tenant", "reader")
	if err != nil {
		t.Fatal(err)
	}
	actor := workitemmodel.Actor{Subject: subject}
	input := workitemmodel.MyWorkQuery{ByDueDate: true, ProjectIDs: []string{"a", "b"}, HandlingStates: []string{"waiting_for_me", "frozen"}}
	normalized, err := input.Normalize(actor)
	if err != nil {
		t.Fatal(err)
	}
	pos, err := readMyWorkPosition(actor, normalized)
	if err != nil {
		t.Fatal(err)
	}
	pos.ProjectID, pos.RecordID = "a", "019b76da-a800-7afb-8cc7-19e3a0ae7731"
	for _, due := range []string{"2028-02-29", ""} {
		pos.DueDate = due
		input.Cursor, err = pos.cursor()
		if err != nil {
			t.Fatal(err)
		}
		input.Limit = 10
		slices.Reverse(input.ProjectIDs)
		slices.Reverse(input.HandlingStates)
		again, err := input.Normalize(actor)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := readMyWorkPosition(actor, again); err != nil || got != pos {
			t.Fatalf("continuation = %+v, %v", got, err)
		}
	}
	pos.DueDate = "0000-01-01"
	yearZero, err := pos.cursor()
	if err != nil {
		t.Fatal(err)
	}
	for _, cursor := range []string{yearZero, input.Cursor + "\n", "not-base64!", strings.Repeat("x", 513)} {
		normalized.Cursor = cursor
		if _, err := readMyWorkPosition(actor, normalized); !errs.HasCode(err, "invalid_cursor") {
			t.Fatalf("invalid cursor returned %v", err)
		}
	}
}

func TestMyWorkPage(t *testing.T) {
	const day = "2031-01-02"
	input := workitemmodel.MyWorkQuery{ByDueDate: true, HandlingStates: []string{workitemmodel.MyWorkWaitingForMe}, Limit: 1}
	entries := func() []myWorkEntry {
		return []myWorkEntry{
			{projectID: "a", recordID: "1", reasons: []workitemmodel.MyWorkReason{
				workitemmodel.MyWorkAssignment("2031-01-01", false),
				{Kind: "node", NodeID: "build", HandlingState: workitemmodel.MyWorkWaitingForMe},
			}},
			{projectID: "b", recordID: "1", after: true, reasons: []workitemmodel.MyWorkReason{
				{Kind: "node", NodeID: "build", HandlingState: workitemmodel.MyWorkWaitingForMe, DueDate: day},
			}},
			{projectID: "c", recordID: "2", after: true, reasons: []workitemmodel.MyWorkReason{
				{Kind: "node", NodeID: "build", HandlingState: workitemmodel.MyWorkWaitingForMe},
			}},
		}
	}
	dates := map[workitemtx.MyWorkNodeKey]string{{ProjectID: "a", RecordID: "1", NodeID: "build"}: day}
	page, err := myWorkPage(entries(), dates, input, myWorkPosition{})
	want := workitemmodel.MyWorkSummary{WaitingForMe: 3, InProgress: 1}
	if err != nil || len(page.Items) != 1 || page.Items[0].Project.ID != "a" || page.Items[0].DueDate != day || page.NextCursor == "" ||
		page.Summary == nil || *page.Summary != want || !slices.Equal(page.DueDates, []workitemmodel.MyWorkDueDate{{DueDate: day, Count: 2}, {Count: 1}}) {
		t.Fatalf("first page = %+v, %v", page, err)
	}
	input.Cursor, input.Limit = page.NextCursor, 2
	next, err := myWorkPage(entries(), dates, input, myWorkPosition{DueDate: day, ProjectID: "a", RecordID: "1"})
	if err != nil || len(next.Items) != 2 || next.Items[0].Project.ID != "b" || next.Items[1].DueDate != "" ||
		next.Summary != nil || next.DueDates != nil || next.NextCursor != "" {
		t.Fatalf("continuation = %+v, %v", next, err)
	}
}

func TestMyWorkNodeEligibility(t *testing.T) {
	node := myWorkNode{
		id: "review", mode: sql.NullString{Valid: true, String: "role_scope"}, completion: sql.NullString{Valid: true, String: "all"},
		roleIDs: []byte(`["qa"]`), callerRoles: []byte(`["qa"]`), explicit: true, peers: []byte(`[["qa","peer"],["","peer"]]`),
		votes: []byte(`[{"memberId":"first"}]`),
	}
	check := func(want string) {
		t.Helper()
		if got, err := node.handlingState("first", false, false); err != nil || got != want {
			t.Fatalf("handling = %q, %v, want %q", got, err, want)
		}
	}
	check(workitemmodel.MyWorkWaitingForOthers)
	node.rule = []byte(`{"roleIds":["lead"],"groupIds":["writers"]}`)
	check("")
	node.group = true
	check(workitemmodel.MyWorkWaitingForOthers)
	node.explicit = false
	check("")
	node.mode.String = "role_linked"
	node.votes = nil
	check(workitemmodel.MyWorkWaitingForMe)
	node.mode.String = "direct"
	check("")
	node.explicit = true
	check(workitemmodel.MyWorkWaitingForMe)
}

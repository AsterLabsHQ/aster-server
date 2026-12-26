package model

import (
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestMyWorkQuery(t *testing.T) {
	member, err := authz.NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	actor := Actor{Subject: member}
	input := MyWorkQuery{
		ProjectIDs: []string{"z", "a"}, TypeIDs: []string{"story", "bug"},
		HandlingStates: []string{MyWorkWaitingForMe, MyWorkFrozen}, DueDateFrom: "2028-02-29", DueDateTo: "2028-02-29",
	}
	got, err := input.Normalize(actor)
	if err != nil || got.Limit != 50 || !slices.Equal(got.ProjectIDs, []string{"a", "z"}) ||
		!slices.Equal(got.TypeIDs, []string{"bug", "story"}) || !slices.Equal(got.HandlingStates, []string{MyWorkFrozen, MyWorkWaitingForMe}) {
		t.Fatalf("normalized query = %+v, %v", got, err)
	}
	if input.ProjectIDs[0] != "z" || input.TypeIDs[0] != "story" || input.HandlingStates[0] != MyWorkWaitingForMe {
		t.Fatalf("changed original input: %+v", input)
	}
	for _, query := range []MyWorkQuery{
		{HandlingStates: []string{"unknown"}}, {HandlingStates: []string{MyWorkFrozen, MyWorkFrozen}}, {HandlingStates: []string{""}},
		{ProjectIDs: []string{"bad id"}}, {ProjectIDs: []string{"p", "p"}}, {ProjectIDs: make([]string, 101)},
		{TypeIDs: []string{strings.Repeat("a", 129)}}, {TypeIDs: []string{""}}, {TypeIDs: []string{"bug", "bug"}},
		{DueDateFrom: "2026-02-29"}, {DueDateTo: "0000-02-29"}, {DueDateTo: "2030-1-01"},
		{DueDateFrom: "2031-01-01", DueDateTo: "2030-12-31"},
	} {
		if _, err := query.Normalize(actor); !errs.HasCode(err, "invalid_query") {
			t.Errorf("invalid query %+v returned %v", query, err)
		}
	}
	for _, limit := range []int{-1, 101} {
		if _, err := (MyWorkQuery{Limit: limit}).Normalize(actor); !errs.HasCode(err, "invalid_limit") {
			t.Errorf("limit %d returned %v", limit, err)
		}
	}
}

func TestMyWorkReasons(t *testing.T) {
	reasons := []MyWorkReason{
		{Kind: MyWorkReasonNode, NodeID: "c", HandlingState: MyWorkWaitingForMe},
		{Kind: MyWorkReasonNode, NodeID: "z", HandlingState: MyWorkWaitingForMe, DueDate: "2030-01-02"},
		MyWorkAssignment("2030-01-05", false),
		{Kind: MyWorkReasonNode, NodeID: "a", HandlingState: MyWorkWaitingForMe, DueDate: "2030-01-02"},
		{Kind: MyWorkReasonNode, NodeID: "b", HandlingState: MyWorkPendingExecution, DueDate: "2030-01-01"},
	}
	query := MyWorkQuery{}
	summary := MyWorkSummary{}
	matches, due := query.FilterReasons(slices.Clone(reasons), &summary)
	if due != "2030-01-01" || !slices.Equal(matches, []MyWorkReason{reasons[2], reasons[4], reasons[3], reasons[1], reasons[0]}) ||
		summary != (MyWorkSummary{WaitingForMe: 1, InProgress: 1, PendingExecution: 1}) {
		t.Fatalf("default reasons = %+v, due = %q, summary = %+v", matches, due, summary)
	}
	query.HandlingStates = []string{MyWorkWaitingForMe, MyWorkInProgress}
	query.DueDateTo = "2030-01-02"
	summary = MyWorkSummary{}
	matches, due = query.FilterReasons(slices.Clone(reasons), &summary)
	if due != "2030-01-02" || !slices.Equal(matches, []MyWorkReason{reasons[3], reasons[1]}) ||
		summary != (MyWorkSummary{WaitingForMe: 1, PendingExecution: 1}) {
		t.Fatalf("filtered reasons = %+v, due = %q, summary = %+v", matches, due, summary)
	}
	query.DueDateFrom, query.DueDateTo = "2030-01-03", ""
	matches, due = query.FilterReasons(slices.Clone(reasons), nil)
	if !slices.Equal(matches, []MyWorkReason{reasons[2]}) || due != "2030-01-05" {
		t.Fatalf("open range = %+v, due = %q", matches, due)
	}
	frozen := MyWorkAssignment("", true)
	if frozen.HandlingState != MyWorkFrozen {
		t.Fatalf("frozen assignee = %+v", frozen)
	}
}

func TestMemberActionGranted(t *testing.T) {
	rule := &configmodel.WorkItemActionRule{ProjectEditors: true, Creator: true, Assignees: true, RoleIDs: []string{"lead"}}
	roles := map[string][]string{"lead": {"member"}, "owner": {"other"}}
	if !MemberActionGranted(rule, "member", false, false, false, roles) ||
		!MemberActionGranted(rule, "other", true, false, false, roles) ||
		!MemberActionGranted(rule, "other", false, true, false, roles) ||
		!MemberActionGranted(rule, "other", false, false, true, roles) ||
		MemberActionGranted(rule, "other", false, false, false, roles) {
		t.Fatal("member grants did not follow the current action rule")
	}
}

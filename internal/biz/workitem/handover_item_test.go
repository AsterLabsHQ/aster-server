package workitem

import (
	"maps"
	"slices"
	"testing"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestHandoverAssignments(t *testing.T) {
	before := Record{
		AssigneeIDs: []string{"alice", "bob", "cai"},
		RoleAssignments: map[string][]string{
			"developer": {"alice", "bob"},
			"reviewer":  {"bob", "cai"},
			"owner":     {"alice"},
		},
	}
	input := MemberHandoverInput{
		MemberID: "bob", SuccessorID: "cai",
		Kinds: []string{workitemmodel.HandoverAssignee, workitemmodel.HandoverRoles},
	}
	assignees, roles := HandoverAssignments(input, before)
	want := map[string][]string{"developer": {"alice", "cai"}, "reviewer": {"cai"}, "owner": {"alice"}}
	if !slices.Equal(assignees, []string{"alice", "cai"}) || !maps.EqualFunc(roles, want, slices.Equal[[]string]) {
		t.Fatalf("assignees %v, roles %v", assignees, roles)
	}
	if !slices.Equal(before.AssigneeIDs, []string{"alice", "bob", "cai"}) ||
		!slices.Equal(before.RoleAssignments["developer"], []string{"alice", "bob"}) ||
		!slices.Equal(before.RoleAssignments["reviewer"], []string{"bob", "cai"}) {
		t.Fatalf("changed history input %+v", before)
	}
	if ids, next := HandoverAssignments(input, Record{AssigneeIDs: assignees, RoleAssignments: roles}); ids != nil || next != nil {
		t.Fatalf("replay changed assignees %v or roles %v", ids, next)
	}
	for _, kind := range []string{workitemmodel.HandoverAssignee, workitemmodel.HandoverRoles, workitemmodel.HandoverNodeOwners} {
		t.Run(kind, func(t *testing.T) {
			selected := input
			selected.Kinds = []string{kind}
			ids, next := HandoverAssignments(selected, before)
			if (ids != nil) != (kind == workitemmodel.HandoverAssignee) || (next != nil) != (kind == workitemmodel.HandoverRoles) {
				t.Fatalf("assignees %v, roles %v", ids, next)
			}
		})
	}
}

func TestHandoverNodeMembers(t *testing.T) {
	input := MemberHandoverInput{MemberID: "cai", SuccessorID: "alice", Kinds: []string{workitemmodel.HandoverNodeOwners}}
	for _, tc := range []struct {
		name   string
		phase  string
		before []string
		want   []string
	}{
		{"sole active", "active", []string{"cai"}, []string{"alice"}},
		{"already selected", "active", []string{"alice", "cai"}, []string{"alice"}},
		{"future", "inactive", []string{"bob", "cai"}, []string{"alice", "bob"}},
		{"waiting", "waiting", []string{"cai"}, []string{"alice"}},
		{"completed", "completed", []string{"cai"}, nil},
		{"skipped", "skipped", []string{"cai"}, nil},
		{"unrelated", "active", []string{"bob"}, nil},
		{"empty", "active", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := slices.Clone(tc.before)
			got := HandoverNodeMembers(input, tc.phase, false, tc.before)
			if !slices.Equal(got, tc.want) || (got == nil) != (tc.want == nil) || !slices.Equal(before, tc.before) {
				t.Fatalf("before %v, got %v, want %v", tc.before, got, tc.want)
			}
		})
	}
	if got := HandoverNodeMembers(input, "inactive", true, []string{"cai"}); got != nil {
		t.Fatalf("closed workflow reassigned an unused branch to %v", got)
	}
	input.Kinds = []string{workitemmodel.HandoverRoles}
	if got := HandoverNodeMembers(input, "active", false, []string{"cai"}); got != nil {
		t.Fatalf("roles-only handover selected node owners %v", got)
	}
}

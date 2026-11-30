package store

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

func TestNodeAssigneeDefaultUnionIsBoundedWithoutMutatingBindings(t *testing.T) {
	node := ProjectWorkflowNode{AssigneeMode: NodeAssigneeModeDirect, AssigneeDefaults: &NodeAssigneeDefaults{
		Mode: NodeAssigneeDefaultsUnion,
		Rules: []NodeAssigneeDefaultRule{
			{BusinessLineKey: "delivery", BindingKey: "one"}, {BusinessLineKey: "delivery", BindingKey: "two"},
		},
	}}
	var initial []string
	for i := maxRecordNodeAssignees - 1; i >= 0; i-- {
		initial = append(initial, fmt.Sprintf("member-%02d", i))
	}
	before := slices.Clone(initial)
	bindings := map[string][]string{"one": initial, "two": {initial[0]}}
	people, err := resolveNodeAssigneeDefaults(node, Record{}, "delivery", bindings)
	if err != nil || len(people) != maxRecordNodeAssignees || !slices.IsSorted(people) || !slices.Equal(bindings["one"], before) {
		t.Fatalf("deduplication, sorting, or binding isolation failed: %v (%v)", people, err)
	}
	bindings["two"] = []string{"another-member"}
	_, err = resolveNodeAssigneeDefaults(node, Record{}, "delivery", bindings)
	var problem *Error
	if !errors.As(err, &problem) || problem.Code != "node_assignee_default_limit" {
		t.Fatalf("overflow must report the configured limit, got %v", err)
	}
}

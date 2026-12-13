package model

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestNodeAssigneeDefaultUnionIsBoundedWithoutMutatingBindings(t *testing.T) {
	node := configmodel.ProjectWorkflowNode{AssigneeMode: NodeAssigneeModeDirect, AssigneeDefaults: &configmodel.NodeAssigneeDefaults{
		Mode: NodeAssigneeDefaultsUnion,
		Rules: []configmodel.NodeAssigneeDefaultRule{
			{BusinessLineKey: "delivery", BindingKey: "one"}, {BusinessLineKey: "delivery", BindingKey: "two"},
		},
	}}
	var initial []string
	for i := MaxRecordNodeAssignees - 1; i >= 0; i-- {
		initial = append(initial, fmt.Sprintf("member-%02d", i))
	}
	before := slices.Clone(initial)
	bindings := map[string][]string{"one": initial, "two": {initial[0]}}
	people, err := ResolveNodeAssigneeDefaults(node, Record{}, "delivery", bindings)
	if err != nil || len(people) != MaxRecordNodeAssignees || !slices.IsSorted(people) || !slices.Equal(bindings["one"], before) {
		t.Fatalf("deduplication, sorting, or binding isolation failed: %v (%v)", people, err)
	}
	bindings["two"] = []string{"another-member"}
	_, err = ResolveNodeAssigneeDefaults(node, Record{}, "delivery", bindings)
	var problem *errs.Error
	if !errors.As(err, &problem) || problem.Code != "node_assignee_default_limit" {
		t.Fatalf("overflow must report the configured limit, got %v", err)
	}
}

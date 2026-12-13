package workitem

import (
	"encoding/json"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestNodeAssigneeDefaultInputsChanged(t *testing.T) {
	defaults := &configmodel.NodeAssigneeDefaults{
		Rules: []configmodel.NodeAssigneeDefaultRule{{
			BusinessLineKey: "delivery",
			Conditions:      []configmodel.ProjectFormCondition{{FieldID: "priority", Equals: json.RawMessage(`"high"`)}},
			RoleIDs:         []string{"lead"},
		}},
		Fallback: &configmodel.NodeAssigneeDefaultSource{RoleIDs: []string{"review"}},
	}
	node := configmodel.ProjectWorkflowNode{AssigneeMode: workitemmodel.NodeAssigneeModeRoleScope, RoleIDs: []string{"lead", "review", "observer"}, AssigneeDefaults: defaults}
	before := workitembiz.Record{
		Values:          map[string]json.RawMessage{"priority": json.RawMessage(`"low"`), "unrelated": json.RawMessage(`true`)},
		RoleAssignments: map[string][]string{"lead": {"a", "b"}, "review": {"c"}, "observer": {"d"}},
	}
	after := workitembiz.Record{
		Values:          map[string]json.RawMessage{"priority": json.RawMessage(` "l\u006fw" `), "unrelated": json.RawMessage(`false`)},
		RoleAssignments: map[string][]string{"lead": {"b", "a"}, "review": {"c"}, "observer": {"e"}},
	}
	if nodeAssigneeDefaultInputsChanged(node, before, after, "delivery", "delivery") {
		t.Fatal("unrelated edits, equivalent JSON, and reordered source members must leave a cleared roster empty")
	}
	if !nodeAssigneeDefaultInputsChanged(node, before, after, "delivery", "maintenance") {
		t.Fatal("leaving a configured routing key must reconsider the fallback")
	}
	after.Values["priority"] = json.RawMessage(`"high"`)
	if !nodeAssigneeDefaultInputsChanged(node, before, after, "delivery", "delivery") {
		t.Fatal("changing a condition field must reconsider the rule")
	}
	after.Values["priority"] = before.Values["priority"]
	after.RoleAssignments["lead"] = []string{"b", "e"}
	if !nodeAssigneeDefaultInputsChanged(node, before, after, "delivery", "delivery") {
		t.Fatal("changing members of a conditional source role must reconsider the roster")
	}
	after.RoleAssignments["lead"] = before.RoleAssignments["lead"]
	after.RoleAssignments["review"] = []string{"e"}
	if !nodeAssigneeDefaultInputsChanged(node, before, after, "delivery", "delivery") {
		t.Fatal("changing members of a fallback source role must reconsider the roster")
	}
}

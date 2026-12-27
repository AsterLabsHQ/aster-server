package definition

import (
	"slices"
	"testing"
)

func TestProjectSettingsAccessRequests(t *testing.T) {
	before := ProjectSettings{ProjectID: "p", Name: "旧名称", AccessRequestsEnabled: true}
	input := UpdateProjectSettingsInput{Name: "新名称", ExpectedName: before.Name}
	after, changes := input.Apply(before)
	if after.ProjectID != before.ProjectID || !after.AccessRequestsEnabled || !slices.Equal(changes, []string{"name"}) {
		t.Fatalf("rename lost access policy: %+v %v", after, changes)
	}
	input.AccessRequestsEnabled = new(false)
	after, changes = input.Apply(after)
	if after.AccessRequestsEnabled || !slices.Equal(changes, []string{"accessRequestsEnabled"}) {
		t.Fatalf("explicit disable ignored: %+v %v", after, changes)
	}
	if _, changes = input.Apply(after); len(changes) != 0 {
		t.Fatalf("replay changed %v", changes)
	}
	rename := UpdateProjectSettingsInput{Name: "另一名称", ExpectedName: after.Name}
	if renamed, fields := rename.Apply(after); renamed.AccessRequestsEnabled || !slices.Equal(fields, []string{"name"}) {
		t.Fatalf("rename reopened requests: %+v %v", renamed, fields)
	}
	if _, changes = input.Apply(before); !slices.Equal(changes, []string{"name", "accessRequestsEnabled"}) {
		t.Fatalf("combined change: %v", changes)
	}
}

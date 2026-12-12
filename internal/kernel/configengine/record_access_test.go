package configengine

import "testing"

func TestEntityTypeUnrestricted(t *testing.T) {
	cases := []struct {
		name string
		kind Type
		want bool
	}{
		{name: "normalized project empty string", kind: Type{Visibility: ""}, want: true},
		{name: "explicit project", kind: Type{Visibility: "project"}, want: true},
		{name: "participants restricted", kind: Type{Visibility: "participants"}, want: false},
		{name: "read group restricted", kind: Type{Visibility: "", ReadGroupIDs: []string{"grp-1"}}, want: false},
		{name: "visibility rules restricted", kind: Type{Visibility: "", VisibilityRules: []WorkItemVisibilityRule{{ID: "r1"}}}, want: false},
	}
	for _, tc := range cases {
		if got := EntityTypeUnrestricted(tc.kind); got != tc.want {
			t.Errorf("%s: EntityTypeUnrestricted(%+v) = %v, want %v", tc.name, tc.kind, got, tc.want)
		}
	}
}

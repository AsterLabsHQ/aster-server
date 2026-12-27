package workitem

import (
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

func TestRemovalOrderKeepsUnresolvedDependencies(t *testing.T) {
	owner := workitembiz.Record{ID: "owner", Workflow: defaultWorkflow(), Status: "in_progress"}
	records := map[string]workitembiz.Record{
		owner.ID:    owner,
		"child":     {ID: "child", OwnerID: owner.ID},
		"successor": {ID: "successor", PredecessorIDs: []string{owner.ID}},
	}
	refs := map[string]removalReferences{"owner": {}, "child": {}, "successor": {}}
	indexRemovalOrder(refs, records)
	access := recordAccess{facts: &recordFacts{removals: refs}}
	for _, tc := range []struct {
		name     string
		deleting bool
		earlier  []string
		code     string
	}{
		{"rejected child", false, []string{"successor"}, "record_has_active_children"},
		{"rejected successor", false, []string{"child"}, "record_has_active_dependents"},
		{"delete with outstanding successor", true, []string{"child"}, "record_delete_blocked"},
		{"archive after both", false, []string{"child", "successor"}, ""},
		{"delete after both", true, []string{"child", "successor"}, ""},
		{"another plan still blocked", false, nil, "record_has_active_children"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := access.checkRemoval(t.Context(), owner, tc.earlier, tc.deleting)
			if tc.code == "" && err != nil || tc.code != "" && !errs.HasCode(err, tc.code) {
				t.Fatalf("checkRemoval = %v, want %q", err, tc.code)
			}
		})
	}
}

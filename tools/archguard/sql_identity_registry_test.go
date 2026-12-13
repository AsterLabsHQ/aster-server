package archguard

import (
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

func TestIdentitySchemaDeltaRequiresExactRegisteredChanges(t *testing.T) {
	old := archmap.SQLFunction{Name: "identity_old", Signature: "identity_old()", Owner: "identity", DefinitionSHA256: "before"}
	replacement := old
	replacement.DefinitionSHA256 = "after"
	foreign := archmap.SQLFunction{Name: "unrelated", Signature: "unrelated()", Owner: "planning", DefinitionSHA256: "unchanged"}
	base := func() archmap.SQLInventory {
		return archmap.SQLInventory{Functions: []archmap.SQLFunction{old, foreign}}
	}

	t.Run("applies exact definition", func(t *testing.T) {
		inventory := base()
		delta := identitySchemaRegister{Functions: sqlSchemaDelta[archmap.SQLFunction]{
			Replaced: []sqlSchemaReplacement[archmap.SQLFunction]{{Before: old, After: replacement}},
		}}
		if err := applyIdentitySchemaRegister(&inventory, delta); err != nil {
			t.Fatal(err)
		}
		if inventory.Functions[0].DefinitionSHA256 != "after" || inventory.Functions[1].DefinitionSHA256 != "unchanged" {
			t.Fatalf("unexpected active definitions: %+v", inventory.Functions)
		}
	})

	for _, test := range []struct {
		name  string
		delta sqlSchemaDelta[archmap.SQLFunction]
		want  string
	}{
		{
			name:  "cannot remove another domain",
			delta: sqlSchemaDelta[archmap.SQLFunction]{Removed: []archmap.SQLFunction{foreign}},
			want:  "invalid or duplicate",
		},
		{
			name:  "cannot add an existing function",
			delta: sqlSchemaDelta[archmap.SQLFunction]{Added: []archmap.SQLFunction{old}},
			want:  "already exists",
		},
		{
			name:  "cannot remove a different definition",
			delta: sqlSchemaDelta[archmap.SQLFunction]{Removed: []archmap.SQLFunction{replacement}},
			want:  "does not match",
		},
		{
			name: "cannot replace a different identity",
			delta: sqlSchemaDelta[archmap.SQLFunction]{
				Replaced: []sqlSchemaReplacement[archmap.SQLFunction]{{Before: old, After: foreign}},
			},
			want: "invalid function replacement",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			inventory := base()
			err := applyIdentitySchemaRegister(&inventory, identitySchemaRegister{Functions: test.delta})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("expected %q, got %v", test.want, err)
			}
		})
	}
}

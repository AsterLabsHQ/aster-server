package api

import (
	"os"
	"strings"
	"testing"

	"ones.local/backend/internal/authz"
)

func TestGeneratedPermissionDocumentMatchesCatalog(t *testing.T) {
	filename := "../../api/permissions.md"
	raw, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	if got := AuthorizationDocument(); got != strings.ReplaceAll(string(raw), "\r\n", "\n") {
		t.Fatal("authorization catalog changed, run go generate ./internal/api")
	}
}

func TestPermissionCatalogHasUnambiguousDecisionPoints(t *testing.T) {
	const knownSubjects = authz.Member | authz.Installation | authz.Delegated | authz.Process
	seen := make(map[string]bool)
	for _, point := range authz.Permissions() {
		id := point.ID()
		if seen[id] || point.Resource == "" || point.Action == "" {
			t.Fatalf("duplicate or invalid permission point %q", id)
		}
		seen[id] = true
		if point.Subjects == 0 || point.Subjects&^knownSubjects != 0 || point.Policy == "" || point.Lifecycle == "" {
			t.Errorf("missing or invalid authority metadata for %s", id)
		}
		switch point.Denial {
		case authz.Conceal, authz.Forbid, authz.Omit:
		default:
			t.Errorf("unclassified denial for %s", id)
		}
		if point.Subjects&authz.Installation == 0 && point.InstallationScope != "" {
			t.Errorf("installation scope on %s without an installation subject", id)
		}
	}
}

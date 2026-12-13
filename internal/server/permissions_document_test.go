package server

import (
	"os"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

func TestGeneratedPermissionDocumentMatchesCatalog(t *testing.T) {
	filename := "../../api/permissions.md"
	raw, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	if got := AuthorizationDocument(); got != strings.ReplaceAll(string(raw), "\r\n", "\n") {
		t.Fatal("authorization catalog changed, run go generate ./internal/server")
	}
}

func TestPermissionCatalogHasUnambiguousDecisionPoints(t *testing.T) {
	const knownSubjects = authz.Member | authz.Installation | authz.Delegated | authz.Process | authz.Runtime | authz.AgentDelegated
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
		if point.Subjects&authz.Installation == 0 && point.InstallationScopeLabel() != "" {
			t.Errorf("installation scope on %s without an installation subject", id)
		}
	}
}

func TestPermissionCatalogDraftAndSearchScopeForms(t *testing.T) {
	edit, ok := authz.PermissionByID("record_plan_draft.edit")
	if !ok || edit.InstallationScope != "work_items:write" || edit.AdditionalInstallationScope != "work_items:read" ||
		edit.InstallationScopeLabel() != "work_items:read + work_items:write" {
		t.Fatalf("draft edit must check write before read: %+v", edit)
	}
	for _, id := range []string{"global_search.query", "global_search.suggest"} {
		search, ok := authz.PermissionByID(id)
		projects, workItems := search.SearchInstallationScopes()
		if !ok || search.InstallationScope != "" || search.AdditionalInstallationScope != "" ||
			projects != "projects:read" || workItems != "work_items:read" ||
			search.InstallationScopeLabel() != "projects:read or work_items:read" {
			t.Fatalf("%s must authorize categories individually: %+v", id, search)
		}
	}
}

func TestPermissionCatalogImportUsesOnlyWriteScope(t *testing.T) {
	for _, action := range []string{"template", "create", "read", "mapping", "preview", "apply", "cancel", "errors", "execute"} {
		id := "record_import." + action
		point, ok := authz.PermissionByID(id)
		if !ok || point.Subjects&authz.Installation == 0 ||
			point.InstallationScope != "work_items:write" || point.AdditionalInstallationScope != "" ||
			point.InstallationScopeLabel() != "work_items:write" {
			t.Errorf("%s must use only the installation write scope: %+v", id, point)
		}
	}
}

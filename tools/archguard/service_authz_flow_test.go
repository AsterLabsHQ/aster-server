package archguard

import (
	"maps"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

func TestAuthzBranchTemplates(t *testing.T) {
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module github.com/AsterLabsHQ/aster-server\n\ngo 1.26\n")
	writePackageFixture(t, root, "internal/data/authzsql/branches.go", `package authzsql
func tables(b bool) string {
	var tbl string
	if b { tbl = "records" } else { tbl = "projects" }
	return "SELECT 1 FROM " + tbl
}
func switchTables(i int) string {
	tbl := "unreachable"
	switch n := i; n {
	case 1: tbl = "users"
	case 2: return "SELECT 1 FROM early"
	case 3: panic("invalid")
	default: tbl = "members"
	}
	return "SELECT 1 FROM " + tbl
}
func nested(i int) string {
	tbl := "unreachable"
	if i > 0 {
		if i == 1 { return "SELECT 1 FROM direct" } else { panic("invalid") }
	} else if i < 0 {
		tbl = "accounts"
	} else {
		tbl = "groups"
	}
	return "SELECT 1 FROM " + tbl
}
func keywords(b bool) string {
	var kw string
	if b { kw = " FROM " } else { kw = " JOIN " }
	return "SELECT 1" + kw + "items"
}
func fallthroughTable(i int) string {
	var name string
	switch i {
	case 1: name = "team_"; fallthrough
	default: name += "roles"
	}
	return "SELECT 1 FROM " + name
}
func empty(b bool) string {
	var tbl string
	if b { tbl = "events" }
	return "SELECT 1 FROM " + tbl
}
func aliased(b bool) string {
	var tbl string
	if b { tbl = "changes" }
	return "SELECT r.id FROM " + tbl + " AS r JOIN \"" + tbl + "\" AS x ON r.id = x.id"
}
func optionalJoin(b bool) string {
	var tbl string
	if b { tbl = "logs" }
	return "SELECT 1 FROM records JOIN " + tbl + " ON true JOIN users ON true"
}
func optionalPrefix(b bool) string {
	var prefix string
	if b { prefix = "team_" }
	return "SELECT 1 FROM " + prefix + "members"
}
func independent(b bool) string {
	tbl := "space_"
	if b { tbl = "spaces" } else { tbl += "users" }
	return "SELECT 1 FROM " + tbl
}
`)
	loaded, err := loadProduction(t.Context(), root, []listedPackage{{ImportPath: authzSQLImport}})
	if err != nil {
		t.Fatal(err)
	}
	want := make(map[string]bool)
	var inventory archmap.SQLInventory
	for _, name := range []string{
		"records", "projects", "users", "early", "members", "direct", "accounts", "groups",
		"items", "team_roles", "roles", "events", "changes", "logs", "team_members", "spaces", "space_users",
	} {
		inventory.Tables = append(inventory.Tables, archmap.SQLTable{Name: name, Owner: "identity"})
		want[name] = true
	}
	reads, err := serviceReads(root, "", []ManagedPackage{{ImportPath: authzSQLImport}}, loaded, inventory)
	if err != nil {
		t.Fatal(err)
	}
	if got := reads[authzSQLImport]; !maps.Equal(got, want) {
		t.Fatalf("authzsql reads = %v, want %v", got, want)
	}
}

func TestAuthzUnresolvedBranches(t *testing.T) {
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module github.com/AsterLabsHQ/aster-server\n\ngo 1.26\n")
	cases := []struct{ name, body, problem string }{
		{"missing_else", `tbl := "miss_if"; if b { tbl = "records" }`, `unknown relation "miss_if"`},
		{"missing_default", `tbl := "miss_switch"; switch { case b: tbl = "records" }`, `unknown relation "miss_switch"`},
		{"empty_case", `tbl := "miss_case"; switch { case b: default: tbl = "records" }`, `unknown relation "miss_case"`},
		{"early_break", `var tbl string; switch { default: if b { tbl = "miss_break"; break }; tbl = "records" }`, `unknown relation "miss_break"`},
		{"bad_else", `var tbl string; if b { tbl = "records" } else { tbl = "miss_else" }`, `unknown relation "miss_else"`},
		{"bad_default", `var tbl string; switch { case b: tbl = "records"; default: tbl = "miss_default" }`, `unknown relation "miss_default"`},
		{"dynamic_case", `var tbl string; switch { case b: tbl = raw; default: tbl = "records" }`, "dynamic SQL relation"},
		{"dynamic_else", `var tbl string; if b { tbl = "records" } else { tbl = raw }`, "dynamic SQL relation"},
		{"keyword_from", `var kw string; if b { kw = " FROM " } else { kw = " WHERE " }; tbl := "records WHERE EXISTS (SELECT 1" + kw + "miss_from)"`, `unknown relation "miss_from"`},
		{"keyword_join", `var kw string; if b { kw = " WHERE " } else { kw = " JOIN " }; tbl := "records" + kw + "miss_join"`, `unknown relation "miss_join"`},
		{"optional_prefix", `var p string; if b { p = "team_" }; tbl := p + "miss_prefix"`, `unknown relation "miss_prefix"`},
		{"shadow_panic", `panic := func(string) {}; tbl := "miss_shadow"; if b { panic("invalid") } else { tbl = "records" }`, `unknown relation "miss_shadow"`},
		{"bad_return", `var tbl string; if b { return "SELECT 1 FROM miss_return" } else { tbl = "records" }`, `unknown relation "miss_return"`},
	}
	for _, tc := range cases {
		source := "package authzsql\nfunc " + tc.name + "(b bool, raw string) string { " + tc.body + `; return "SELECT 1 FROM " + tbl }`
		writePackageFixture(t, root, "internal/data/authzsql/"+tc.name+".go", source)
	}
	loaded, err := loadProduction(t.Context(), root, []listedPackage{{ImportPath: authzSQLImport}})
	if err != nil {
		t.Fatal(err)
	}
	inventory := archmap.SQLInventory{Tables: []archmap.SQLTable{{Name: "records", Owner: "workitem"}}}
	_, err = serviceReads(root, "", []ManagedPackage{{ImportPath: authzSQLImport}}, loaded, inventory)
	if err == nil {
		t.Fatal("accepted unknown or dynamic branch")
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for line := range strings.SplitSeq(err.Error(), "\n") {
				if strings.Contains(line, "/"+tc.name+".go:") && strings.Contains(line, tc.problem) {
					return
				}
			}
			t.Fatalf("missing %q for %s.go in %v", tc.problem, tc.name, err)
		})
	}
}

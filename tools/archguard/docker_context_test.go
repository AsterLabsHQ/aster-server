package archguard

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/moby/patternmatcher"
	"github.com/moby/patternmatcher/ignorefile"
)

func backendBuildEntries(b serviceBoundaries) []string {
	// backend.Dockerfile defaults to server. Both gateways use gateway.Dockerfile.
	entries := []string{"./cmd/server"}
	for _, service := range b.Services {
		if service.Status == "deployed" {
			entries = append(entries, "./"+service.Entry)
		}
	}
	slices.Sort(entries)
	return entries
}

func TestBackendBuildContextEmbeds(t *testing.T) {
	root := filepath.Join("..", "..")
	b, err := readServiceBoundaries(root)
	if err != nil {
		t.Fatal(err)
	}
	module, packages, err := listPackagesFor(t.Context(), root, serviceTarget, backendBuildEntries(b)...)
	if err != nil {
		t.Fatal(err)
	}
	ignore, err := os.ReadFile(filepath.Join(root, ".dockerignore"))
	if err != nil {
		t.Fatal(err)
	}
	matcher, err := dockerIgnoreMatcher(bytes.NewReader(ignore))
	if err != nil {
		t.Fatal(err)
	}
	for file, owners := range embedOwners(module, packages) {
		excluded, err := matcher.MatchesOrParentMatches(file)
		if err != nil {
			t.Fatal(err)
		}
		if excluded {
			t.Errorf(".dockerignore excludes %s required by //go:embed in %v", file, owners)
		}
	}
}

func TestBackendBuildContextDependencyUnion(t *testing.T) {
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module example.com/build\n\ngo 1.26\n")
	const embedded = "import _ \"embed\"\n//go:embed data.txt\nvar data string\n"
	for _, entry := range []string{"server", "project", "openapi"} {
		dir := "cmd/" + entry + "/"
		writePackageFixture(t, root, dir+"data.txt", entry)
		writePackageFixture(t, root, dir+"main.go", "package main\nimport _ \"example.com/build/shared\"\n"+embedded+"func main() {}\n")
	}
	writePackageFixture(t, root, "shared/shared.go", "package shared\nimport _ \"example.com/build/assets\"\n")
	writePackageFixture(t, root, "assets/assets.go", "package assets\n"+embedded)
	writePackageFixture(t, root, "assets/data.txt", "shared")
	writePackageFixture(t, root, "shared/shared_test.go", "package shared\n"+embedded)
	writePackageFixture(t, root, "shared/data.txt", "test only")

	b := serviceBoundaries{Services: map[string]serviceEntry{
		"project":      {Status: "deployed", Entry: "cmd/project"},
		"notification": {Status: "planned", SplitFrom: "project"},
	}}
	module, packages, err := listPackagesFor(t.Context(), root, serviceTarget, backendBuildEntries(b)...)
	if err != nil {
		t.Fatal(err)
	}
	owners := embedOwners(module, packages)
	for _, file := range []string{"cmd/server/data.txt", "cmd/project/data.txt", "assets/data.txt"} {
		if len(owners[file]) != 1 {
			t.Errorf("expected one owner for %s, got %v", file, owners[file])
		}
	}
	if len(owners) != 3 {
		t.Errorf("expected only backend embeds, got %v", owners)
	}
}

func TestDockerContextRules(t *testing.T) {
	const file = "internal/data/schema/runtime_status.sql"
	const base = "**\n!internal/**/*.go\n!internal/data/schema/migrations/*.sql\n"
	for _, tc := range []struct {
		rules        string
		wantExcluded bool
	}{
		{base, true},
		{base + "!" + file, false},
		{base + "!internal/**/*.sql\ninternal/data/schema/", true},
		{base + "!internal/**/*.sql\n**/runtime_status.sql", true},
		{base + "!internal/data/schema/**/*.sql", false},
		{base + "!**.sql", false},
	} {
		matcher, err := dockerIgnoreMatcher(strings.NewReader(tc.rules))
		if err != nil {
			t.Fatal(err)
		}
		if excluded, err := matcher.MatchesOrParentMatches(file); err != nil || excluded != tc.wantExcluded {
			t.Errorf("rules %q: excluded = %v, error = %v, want %v", tc.rules, excluded, err, tc.wantExcluded)
		}
	}
}

func dockerIgnoreMatcher(ignore io.Reader) (*patternmatcher.PatternMatcher, error) {
	patterns, err := ignorefile.ReadAll(ignore)
	if err != nil {
		return nil, err
	}
	return patternmatcher.New(patterns)
}

package archguard

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

func TestBackendBuildContextEmbeds(t *testing.T) {
	root := filepath.Join("..", "..")
	module, packages, err := listPackagesFor(t.Context(), root, serviceTarget)
	if err != nil {
		t.Fatal(err)
	}
	ignore, err := os.ReadFile(filepath.Join(root, ".dockerignore"))
	if err != nil {
		t.Fatal(err)
	}
	for file, owners := range embedOwners(module, packages) {
		included, err := dockerContextIncludes(string(ignore), file)
		if err != nil {
			t.Fatal(err)
		}
		if !included {
			t.Errorf(".dockerignore excludes %s required by //go:embed in %v", file, owners)
		}
	}
}

func TestDockerContextRules(t *testing.T) {
	const file = "internal/data/schema/desired.sql"
	const base = "**\n!internal/**/*.go\n!internal/data/schema/migrations/*.sql\n"
	for _, tc := range []struct {
		rules string
		want  bool
	}{
		{base, false},
		{base + "!" + file, true},
		{base + "!internal/**/*.sql\ninternal/data/schema/", false},
		{base + "!internal/**/*.sql\n**/desired.sql", false},
		{base + "!internal/data/schema/**/*.sql", true},
	} {
		if got, err := dockerContextIncludes(tc.rules, file); err != nil || got != tc.want {
			t.Errorf("rules %q: included = %v, error = %v, want %v", tc.rules, got, err, tc.want)
		}
	}
}

// Match the backend's slash-separated globs in order. A rule matching a
// parent directory also applies to its descendants. The last match wins.
func dockerContextIncludes(ignore, file string) (bool, error) {
	included := true
	parts := strings.Split(file, "/")
	for line := range strings.Lines(strings.TrimPrefix(ignore, "\ufeff")) {
		if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
			continue
		}
		pattern, include := strings.CutPrefix(strings.TrimSpace(line), "!")
		pattern = strings.TrimPrefix(path.Clean(strings.TrimSpace(pattern)), "/")
		globs := strings.Split(pattern, "/")
		for _, glob := range globs {
			if _, err := path.Match(glob, ""); err != nil || glob != "**" && strings.Contains(glob, "**") {
				return false, fmt.Errorf("unsupported .dockerignore pattern %q", pattern)
			}
		}
		if dockerGlobMatches(globs, parts) {
			included = include
		}
	}
	return included, nil
}

func dockerGlobMatches(globs, parts []string) bool {
	if len(globs) == 0 {
		return true
	}
	if globs[0] == "**" {
		return dockerGlobMatches(globs[1:], parts) || len(parts) > 0 && dockerGlobMatches(globs, parts[1:])
	}
	if len(parts) == 0 {
		return false
	}
	match, _ := path.Match(globs[0], parts[0]) // Validated by dockerContextIncludes.
	return match && dockerGlobMatches(globs[1:], parts[1:])
}

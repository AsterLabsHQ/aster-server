package main

import (
	"path/filepath"
	"testing"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

func TestServiceGrantsPath(t *testing.T) {
	repo := t.TempDir()
	t.Chdir(repo)
	want := filepath.Join(repo, archmap.ServiceGrantsFile)
	for _, dir := range []string{"docs/arch", "./docs/arch", "docs/arch/", "docs/other/../arch", filepath.Join(repo, "docs", "arch")} {
		if got, err := serviceGrantsPath(repo, dir); err != nil || got != want {
			t.Errorf("output %q: got %q, %v, want %q", dir, got, err, want)
		}
	}
	custom := filepath.Join(repo, "export")
	if got, err := serviceGrantsPath(repo, custom); err != nil || got != filepath.Join(custom, archmap.ServiceGrantsFile) {
		t.Errorf("custom output: got %q, %v", got, err)
	}
}

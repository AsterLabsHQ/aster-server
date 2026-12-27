package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

func TestCheckOwnershipReport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "table-ownership.yaml")
	const current = "tables: []\r\n"
	if err := os.WriteFile(path, []byte(current), 0644); err != nil {
		t.Fatal(err)
	}
	if err := deliverReport(path, []byte("tables: []\n"), true); err != nil {
		t.Fatal(err)
	}
	if err := deliverReport(path, []byte("tables: [users]\n"), true); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("stale ownership report: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != current {
		t.Fatalf("check changed the report: %v", err)
	}
}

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

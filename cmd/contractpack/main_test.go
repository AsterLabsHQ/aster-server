package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/event"
)

func TestPackageLiveCatalogs(t *testing.T) {
	out := t.TempDir()
	args := []string{
		"-root", "../..", "-out", out, "-commit", strings.Repeat("a", 40),
		"-committed-at", "2026-12-13T01:54:54Z", "-oras-version", "1.4.0", "-oasdiff-version", "1.43.0",
	}
	if err := run(args); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"-verify", out}); err != nil {
		t.Fatal(err)
	}
	read := func(name string, target any) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, target); err != nil {
			t.Fatal(err)
		}
	}
	var got, want []string
	read("permissions.json", &got)
	for _, point := range authz.Permissions() {
		want = append(want, point.ID())
	}
	slices.Sort(want)
	if !slices.Equal(got, slices.Compact(want)) {
		t.Fatal("permission IDs differ from the authorization catalog")
	}
	var catalog struct{ Events []struct{ Name string } }
	read("events.json", &catalog)
	got, want = nil, nil
	for _, entry := range catalog.Events {
		got = append(got, entry.Name)
	}
	for _, entry := range event.EventCatalog() {
		want = append(want, entry.Type)
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatal("event names differ from the subscription catalog")
	}
}

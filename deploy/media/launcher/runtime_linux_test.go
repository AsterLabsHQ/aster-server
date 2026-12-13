package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func bundleFixture(t *testing.T) (string, string) {
	t.Helper()
	dir, root := t.TempDir(), t.TempDir()
	for _, sub := range []string{"input", "output"} {
		if err := os.Mkdir(filepath.Join(dir, sub), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "input/source"), []byte("source"), 0444); err != nil {
		t.Fatal(err)
	}
	return dir, root
}

func TestRuntimeBundle(t *testing.T) {
	dir, root := bundleFixture(t)
	if err := writeBundle(dir, root, "image"); err != nil {
		t.Fatal(err)
	}
	if err := writeBundle(dir, root, "other"); !errors.Is(err, os.ErrExist) {
		t.Fatal("bundle was overwritten")
	}
	data, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Root struct {
			Path     string
			Readonly bool
		}
		Process struct {
			User            struct{ UID, GID int }
			Args, Env       []string
			NoNewPrivileges bool
			Capabilities    map[string][]string
			Rlimits         []struct {
				Type       string
				Soft, Hard int
			}
		}
		Mounts []struct {
			Source, Destination, Type string
			Options                   []string
		}
	}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	p := config.Process
	if config.Root.Path != root || !config.Root.Readonly || p.User.UID != 65532 || p.User.GID != 65532 || !p.NoNewPrivileges {
		t.Fatal("unexpected rootfs or process credentials")
	}
	if !slices.Equal(p.Args, []string{"/usr/local/bin/aster-media", "image"}) ||
		!slices.Equal(p.Env, []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/tmp", "TMPDIR=/tmp"}) {
		t.Fatal("unexpected command or environment")
	}
	for _, name := range []string{"effective", "inheritable", "permitted", "bounding", "ambient"} {
		if caps := p.Capabilities[name]; caps == nil || len(caps) != 0 {
			t.Errorf("unexpected %s capabilities", name)
		}
	}
	want := map[string]int{"RLIMIT_NPROC": 64, "RLIMIT_NOFILE": 128, "RLIMIT_CORE": 0}
	for _, l := range p.Rlimits {
		if n, ok := want[l.Type]; !ok || l.Hard != n || l.Soft != n {
			t.Errorf("unexpected limit: %+v", l)
		}
		delete(want, l.Type)
	}
	if len(want) != 0 {
		t.Fatal("missing guest limits", want)
	}
	mounts := map[string][]string{
		"/input":  {"bind", filepath.Join(dir, "input"), "ro"},
		"/output": {"bind", filepath.Join(dir, "output"), "rw"},
		"/proc":   {"proc", "proc"},
		"/tmp":    {"tmpfs", "tmpfs", "mode=1777", "size=268435456"},
	}
	for _, m := range config.Mounts {
		expected, ok := mounts[m.Destination]
		if !ok || m.Type != expected[0] || m.Source != expected[1] {
			t.Fatalf("unexpected mount: %+v", m)
		}
		for _, flag := range append([]string{"nodev", "noexec", "nosuid"}, expected[2:]...) {
			if !slices.Contains(m.Options, flag) {
				t.Errorf("missing %s on %s", flag, m.Destination)
			}
		}
		delete(mounts, m.Destination)
	}
	if len(mounts) != 0 {
		t.Fatal("missing mounts", mounts)
	}
}

func TestRuntimeRejectsContaminatedStaging(t *testing.T) {
	for _, name := range []string{"input/another", "input/source", "output/previous", "output"} {
		t.Run(name, func(t *testing.T) {
			dir, root := bundleFixture(t)
			path := filepath.Join(dir, name)
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if err := os.Symlink(root, path); err != nil {
				t.Fatal(err)
			}
			if err := writeBundle(dir, root, "image"); err == nil {
				t.Fatal("accepted shared or nonregular entry")
			}
		})
	}
}

func TestSandboxRejectsMissingController(t *testing.T) {
	group := t.TempDir()
	s := sandbox{Cgroup: group, CPUs: 2, Memory: 2 << 30}
	if err := s.checkParent(); err == nil {
		t.Fatal("accepted an ordinary filesystem")
	}
	files := map[string]string{"cpu.max": "200000 100000", "memory.max": "2147483648", "memory.swap.max": "0", "memory.oom.group": "1", "pids.max": "256"}
	for file := range files {
		if err := os.WriteFile(filepath.Join(group, file), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.limit(group); err != nil {
		t.Fatal(err)
	}
	for file, want := range files {
		data, err := os.ReadFile(filepath.Join(group, file))
		if err != nil || string(data) != want {
			t.Errorf("%s: %s, %v", file, data, err)
		}
	}
	if err := os.Remove(filepath.Join(group, "memory.swap.max")); err != nil {
		t.Fatal(err)
	}
	if err := s.limit(group); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing swap controller silently ignored")
	}
	if err := removeGroup(group); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing kill controller silently ignored")
	}
}

func TestRunscCommandAndCancellation(t *testing.T) {
	group := t.TempDir()
	fd, err := os.Open(group)
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	s := sandbox{CPUs: 2}
	cmd := s.command(t.Context(), fd, "/private", "--root=/private/state", "run", "abc")
	want := []string{"/usr/local/bin/runsc", "--platform=systrap", "--network=none", "--ignore-cgroups", "--directfs=false", "--overlay2=none", "--root=/private/state", "run", "abc"}
	if !slices.Equal(cmd.Args, want) || cmd.Dir != "/private" || cmd.Path != want[0] || !slices.Equal(cmd.Env, []string{"PATH=/usr/local/bin:/usr/bin:/bin", "GOMAXPROCS=2"}) {
		t.Fatal("unexpected runsc invocation")
	}
	if !cmd.SysProcAttr.UseCgroupFD || cmd.SysProcAttr.CgroupFD != int(fd.Fd()) || cmd.Cancel == nil {
		t.Fatal("missing cgroup enforcement")
	}
	kill := filepath.Join(group, "cgroup.kill")
	if err := os.WriteFile(kill, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Cancel(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(kill); err != nil || string(data) != "1" {
		t.Fatal("cancellation did not kill entire cgroup")
	}
	if err := os.WriteFile(filepath.Join(group, "cgroup.events"), []byte("frozen 0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := removeGroup(group); err == nil || !strings.Contains(err.Error(), "populated") {
		t.Fatalf("invalid events accepted: %v", err)
	}
}

func TestRuntimeGroupOwnership(t *testing.T) {
	id := strings.Repeat("a", 32)
	if !ownedGroup(mediaGroupPrefix+id) || !ownedGroup(probeGroup) {
		t.Fatal("orphan not recognized")
	}
	for _, name := range []string{id, "manager", "", "aster-media-", mediaGroupPrefix + id + "1", mediaGroupPrefix + strings.ToUpper(id), "aster-media-probe-more"} {
		if ownedGroup(name) {
			t.Errorf("would kill unrelated cgroup %q", name)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := (sandbox{}).Run(ctx, "", "", ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestNullNetMountIsExact(t *testing.T) {
	state := filepath.Join(workDir, strings.Repeat("a", 32), "state")
	line := "80 42 0:4 net:[4026532670] " + state + "/null-netns rw shared:12 - nsfs nsfs rw\n"
	other := strings.Replace(line, state, state+"-other", 1)
	if found, err := nullNetMount(state, other); err != nil || found {
		t.Fatalf("matched unrelated namespace: %v %v", found, err)
	}
	if found, err := nullNetMount(state, other+line); err != nil || !found {
		t.Fatalf("missed namespace: %v %v", found, err)
	}
	for _, bad := range []string{
		line + line,
		strings.Replace(line, "/null-netns", "", 1),
		strings.Replace(line, "/null-netns", "/other", 1),
		strings.Replace(line, "- nsfs", "- tmpfs", 1),
	} {
		if _, err := nullNetMount(state, bad); err == nil {
			t.Fatal("unexpected mount accepted", bad)
		}
	}
}

func TestRuntimeStateCleanupIsPrivateAndIdempotent(t *testing.T) {
	dir, unrelated := t.TempDir(), t.TempDir()
	state := filepath.Join(dir, "state")
	marker := filepath.Join(unrelated, "keep")
	if err := os.WriteFile(marker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(unrelated, state); err != nil {
		t.Fatal(err)
	}
	if err := removeRuntimeState(dir); err == nil {
		t.Fatal("followed substituted state directory")
	}
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(unrelated, filepath.Join(state, "null-netns")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := removeRuntimeState(dir); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Lstat(state); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("state remains", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("removed unrelated file", err)
	}
}

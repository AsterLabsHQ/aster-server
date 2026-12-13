package archguard

import (
	"maps"
	"strings"
	"testing"
)

func TestServiceJobs(t *testing.T) {
	const module = "example.com/archguard-fixture"
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.25.0\n")
	writePackageFixture(t, root, "pkg/jobrunner/runner.go", `package jobrunner
type Queue struct { Name string }
func Periodic(name string) Queue { return Queue{Name: name} }
`)
	writePackageFixture(t, root, "internal/worker/worker_test.go", `package worker
import runner "example.com/archguard-fixture/pkg/jobrunner"
var testQueue = runner.Queue{Name: "test_only"}
`)
	const source = `package worker
import runner "example.com/archguard-fixture/pkg/jobrunner"
type delivery string
const channel delivery = "channel"
var queues = []runner.Queue{{Name: string(channel)}, runner.Periodic("cleanup")}
func start() {
	for _, q := range []string{"open", "seal"} {
		_ = runner.Queue{Name: q}
	}
}
`
	writePackageFixture(t, root, "internal/worker/worker.go", source)
	_, listed, err := listPackages(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	jobs := map[string]string{"open": "asset", "seal": "asset", "cleanup": "asset", "channel": "notification"}
	for _, tc := range []struct{ name, extra, want string }{
		{"registered", "", ""},
		{"new queue", `var q = runner.Queue{Name: "new_queue"}`, `unregistered jobrunner job "new_queue"`},
		{"new periodic", `var q = runner.Periodic("new_periodic")`, `unregistered jobrunner job "new_periodic"`},
		{"stale", "", `unknown job or lease queue "removed"`},
		{"dynamic", `func add(name string) runner.Queue { return runner.Queue{Name: name} }`, "unresolved jobrunner name"},
		{"indirect periodic", `var periodic = runner.Periodic`, "unresolved jobrunner name"},
		{"assigned field", `func change(q runner.Queue) { q.Name = "other" }`, "must be set at construction"},
		{"assigned range variable", `func change() { for _, q := range []string{"open"} { q = "other"; _ = runner.Queue{Name: q} } }`, "unresolved jobrunner name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writePackageFixture(t, root, "internal/worker/worker.go", source+tc.extra)
			registered := maps.Clone(jobs)
			if tc.name == "stale" {
				registered["removed"] = "asset"
			}
			err := checkServiceJobs(t.Context(), root, module, listed, registered)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestServiceLeaseQueues(t *testing.T) {
	const module = "example.com/archguard-fixture"
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.25.0\n")
	writePackageFixture(t, root, "internal/data/jobs/store.go", `package jobs
type Key struct { Queue string }
`)
	writePackageFixture(t, root, "internal/data/agent/claim.go", `package agent
import lease "example.com/archguard-fixture/internal/data/jobs"
const run = "agent_" + "run"
func key() lease.Key { return lease.Key{Queue: run} }
func settle() {
	for _, name := range []string{"open", "seal"} {
		_ = lease.Key{Queue: name}
	}
}
`)
	_, listed, err := listPackages(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	jobs := map[string]string{"agent_run": "agent", "open": "asset", "seal": "asset"}
	if err := checkServiceJobs(t.Context(), root, module, listed, jobs); err != nil {
		t.Fatal(err)
	}
	if err := checkServiceJobs(t.Context(), root, module, listed, nil); err == nil || !strings.Contains(err.Error(), `unregistered lease queue "agent_run"`) {
		t.Fatalf("expected missing lease queue, got %v", err)
	}
	jobs["obsolete"] = "agent"
	if err := checkServiceJobs(t.Context(), root, module, listed, jobs); err == nil || !strings.Contains(err.Error(), `unknown job or lease queue "obsolete"`) {
		t.Fatalf("expected stale lease queue, got %v", err)
	}
	writePackageFixture(t, root, "internal/data/agent/change.go", `package agent
import lease "example.com/archguard-fixture/internal/data/jobs"
func change(k lease.Key) { k.Queue = "new" }
`)
	if err := checkServiceJobs(t.Context(), root, module, listed, jobs); err == nil || !strings.Contains(err.Error(), "jobs.Key.Queue must be set at construction") {
		t.Fatalf("expected lease queue mutation error, got %v", err)
	}
	writePackageFixture(t, root, "internal/data/agent/change.go", `package agent
import lease "example.com/archguard-fixture/internal/data/jobs"
func unknown(name string) lease.Key { return lease.Key{Queue: name} }
`)
	if err := checkServiceJobs(t.Context(), root, module, listed, jobs); err == nil || !strings.Contains(err.Error(), "unresolved lease queue name") {
		t.Fatalf("expected unresolved lease queue, got %v", err)
	}
}

package archguard

import (
	"maps"
	"strconv"
	"strings"
	"testing"
)

const jobAddressError = "address of protected job layout"

func checkJobFixture(t *testing.T, root, module string, listed []listedPackage, jobs map[string]string) error {
	t.Helper()
	loaded, err := loadProduction(t.Context(), root, listed)
	if err != nil {
		t.Fatal(err)
	}
	return checkServiceJobs(root, module, loaded, jobs, nil)
}

func TestSampleJobsAreCheckedSeparately(t *testing.T) {
	const module = "example.com/fixture"
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.26\n")
	writePackageFixture(t, root, "pkg/jobrunner/runner.go", "package jobrunner\ntype Queue struct { Name string }")
	writePackageFixture(t, root, serviceRegistryPath, "version: 1\njobs: {cleanup: project}\n")
	writePackageFixture(t, root, sampleManifestPath, "version: 1\nentry: cmd/sample\njobs: {sample_noop: sample}\n")
	b, err := readServiceBoundaries(root)
	if err != nil {
		t.Fatal(err)
	}
	const source = `package main
import "example.com/fixture/pkg/jobrunner"
func main() { _ = jobrunner.Queue{Name: "QUEUE"} }
`
	for _, tc := range []struct{ name, production, sample, want string }{
		{"separate", "cleanup", "sample_noop", ""},
		{"test job in production", "sample_noop", "sample_noop", `unregistered jobrunner job "sample_noop"`},
		{"production job in sample", "cleanup", "cleanup", sampleManifestPath},
		{"stale sample registration", "cleanup", "", `unknown job or lease queue "sample_noop"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writePackageFixture(t, root, "cmd/project/main.go", strings.ReplaceAll(source, "QUEUE", tc.production))
			writePackageFixture(t, root, "cmd/sample/main.go", strings.ReplaceAll(source, "QUEUE", tc.sample))
			_, listed, err := listPackages(t.Context(), root)
			if err != nil {
				t.Fatal(err)
			}
			loaded, err := loadProduction(t.Context(), root, listed)
			if err != nil {
				t.Fatal(err)
			}
			err = checkServiceJobs(root, module, loaded, b.Jobs, b.sample.Jobs)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestServiceJobs(t *testing.T) {
	const module = "example.com/archguard-fixture"
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.25.0\n")
	writePackageFixture(t, root, "pkg/jobrunner/runner.go", `package jobrunner
type Queue struct { Name string }
func Periodic(name string) Queue { return Queue{Name: name} }
func Start(queues ...Queue) {}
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
		{"defined queue", `type Q runner.Queue; var q = Q{Name: "defined"}`, `unregistered jobrunner job "defined"`},
		{"tagged queue", "type DTO struct { Name string `json:\"name\"` }; var q = DTO{Name: \"tagged\"}", `unregistered jobrunner job "tagged"`},
		{"typed nil", `var _ any = (*runner.Queue)(nil)`, ""},
		{"zero queue", `func empty() runner.Queue { return runner.Queue{Name: ""} }`, ""},
		{"checked queue", `func run() { q := runner.Queue{Name: "open"}; runner.Start(q, runner.Periodic("seal")) }`, ""},
		{"escaped queue", `func run(fill func(any)) { q := runner.Queue{Name: "open"}; fill(&q); runner.Start(q) }`, jobAddressError},
		{"allocated queues", `var qs = new([]runner.Queue)`, jobAddressError},
		{"returned queue", `func run(load func() runner.Queue) { q := load(); runner.Start(q) }`, ""},
		{"zero queue executed", `func run() { runner.Start(runner.Queue{}) }`, "unresolved jobrunner name at execution"},
		{"unrelated start", `func Start(q runner.Queue) {}; func run() { Start(runner.Queue{}) }`, ""},
		{"queue slice", `func run() { qs := []runner.Queue{{Name: "open"}, runner.Periodic("seal")}; runner.Start(qs...) }`, ""},
		{"zero in slice", `func run() { q := runner.Queue{}; qs := []runner.Queue{q}; runner.Start(qs...) }`, ""},
		{"append checked", `func run() { var qs []runner.Queue; qs = append(qs, runner.Queue{Name:"open"}); runner.Start(qs...) }`, ""},
		{"append zero", `func run() { q := runner.Queue{}; qs := append([]runner.Queue{}, q); runner.Start(qs...) }`, ""},
		{"implicit zeros", `func run() { runner.Start(make([]runner.Queue, 2)...) }`, ""},
		{"pointer to literal", `type Q runner.Queue; var q = (*runner.Queue)(&Q{Name: "open"})`, "pointer conversion"},
		{"converted queue", `type Q runner.Queue; var q = runner.Queue(Q{Name: "converted"})`, `unregistered jobrunner job "converted"`},
		{"unknown conversion", `type Q runner.Queue; func add(q Q) runner.Queue { return runner.Queue(q) }`, "unresolved jobrunner name"},
		{"new periodic", `var q = runner.Periodic("new_periodic")`, `unregistered jobrunner job "new_periodic"`},
		{"stale", "", `unknown job or lease queue "removed"`},
		{"dynamic", `func add(name string) runner.Queue { return runner.Queue{Name: name} }`, "unresolved jobrunner name"},
		{"indirect periodic", `var periodic = runner.Periodic`, "unresolved jobrunner name"},
		{"assigned field", `func change(q runner.Queue) { q.Name = "other" }`, "must be set at construction"},
		{"promoted field", `type wrapper struct { runner.Queue }; func change(w wrapper) { w.Name = "other" }`, "must be set at construction"},
		{"field address", `func change(q *runner.Queue) { p := &q.Name; *p = "other" }`, "must be set at construction"},
		{"range address", `func change() { for _, q := range []string{"open"} { p := &q; *p = "other"; _ = runner.Queue{Name: q} } }`, "unresolved jobrunner name"},
		{"unkeyed", `var q = runner.Queue{"unkeyed"}`, `unregistered jobrunner job "unkeyed"`},
		{"assigned range variable", `func change() { for _, q := range []string{"open"} { q = "other"; _ = runner.Queue{Name: q} } }`, "unresolved jobrunner name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writePackageFixture(t, root, "internal/worker/worker.go", source+tc.extra)
			registered := maps.Clone(jobs)
			if tc.name == "stale" {
				registered["removed"] = "asset"
			}
			err := checkJobFixture(t, root, module, listed, registered)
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
	if err := checkJobFixture(t, root, module, listed, jobs); err != nil {
		t.Fatal(err)
	}
	if err := checkJobFixture(t, root, module, listed, nil); err == nil || !strings.Contains(err.Error(), `unregistered lease queue "agent_run"`) {
		t.Fatalf("expected missing lease queue, got %v", err)
	}
	jobs["obsolete"] = "agent"
	if err := checkJobFixture(t, root, module, listed, jobs); err == nil || !strings.Contains(err.Error(), `unknown job or lease queue "obsolete"`) {
		t.Fatalf("expected stale lease queue, got %v", err)
	}
	writePackageFixture(t, root, "internal/data/agent/change.go", `package agent
import lease "example.com/archguard-fixture/internal/data/jobs"
func change(k lease.Key) { k.Queue = "new" }
`)
	if err := checkJobFixture(t, root, module, listed, jobs); err == nil || !strings.Contains(err.Error(), "jobs.Key.Queue must be set at construction") {
		t.Fatalf("expected lease queue mutation error, got %v", err)
	}
	writePackageFixture(t, root, "internal/data/agent/change.go", `package agent
import lease "example.com/archguard-fixture/internal/data/jobs"
func unknown(name string) lease.Key { return lease.Key{Queue: name} }
`)
	if err := checkJobFixture(t, root, module, listed, jobs); err == nil || !strings.Contains(err.Error(), "unresolved lease queue name") {
		t.Fatalf("expected unresolved lease queue, got %v", err)
	}
}

func TestServiceLeaseSources(t *testing.T) {
	const module = "example.com/archguard-fixture"
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.26\n")
	writePackageFixture(t, root, "internal/data/jobs/jobs.go", `package jobs
type Key struct { Queue string }
`)
	writePackageFixture(t, root, "internal/alias/alias.go", `package alias
import "example.com/archguard-fixture/internal/data/jobs"
type K = jobs.Key
`)
	const worker = `package automation
import "example.com/archguard-fixture/internal/alias"
type wrapper struct { alias.K }
type DTO struct { Queue string ` + "`json:\"queue\"`" + ` }
const queue = "automation_deadline"
func scanAutomationJob(ctx, row int, q string) alias.K {
	return alias.K{Queue: q}
}
var k = scanAutomationJob(0, 0, queue)
var registered = alias.K{Queue: queue}
`
	const path = "internal/data/automation/worker.go"
	writePackageFixture(t, root, path, worker)
	_, listed, err := listPackages(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, source, want string }{
		{"registered", worker, ""},
		{"registered list", worker + `func start() { for _, q := range []string{queue} { scanAutomationJob(0, 0, q) } }`, ""},
		{"sparse array", worker + `func start() { for _, q := range [2]string{queue} { scanAutomationJob(0, 0, q) } }`, "unresolved lease queue name"},
		{"new lease", strings.Replace(worker, "0, 0, queue", `0, 0, "new_lease"`, 1), `unregistered lease queue "new_lease"`},
		{"dynamic", worker + `func start(q string) { scanAutomationJob(0, 0, q) }`, "unresolved lease queue name"},
		{"indirect", worker + `var scan = scanAutomationJob`, "unresolved lease queue name"},
		{"reassigned parameter", strings.Replace(worker, "return alias.K", `q = "other"; return alias.K`, 1), "unresolved lease queue name"},
		{"alias", worker + `var bad = alias.K{Queue: "alias"}`, `unregistered lease queue "alias"`},
		{"defined key", worker + `type K alias.K; var k2 = K{Queue: "new_lease"}`, `unregistered lease queue "new_lease"`},
		{"converted key", worker + `type K alias.K; var k2 = alias.K(K{Queue: "new_lease"})`, `unregistered lease queue "new_lease"`},
		{"local conversion", worker + `type K alias.K; func f() alias.K { k := K{Queue: queue}; return alias.K(k) }`, ""},
		{"unknown conversion", worker + `type K alias.K; func f(k K) alias.K { return alias.K(k) }`, "unresolved lease queue name"},
		{"mutated conversion", worker + `type K alias.K; func f() alias.K { k := K{Queue: queue}; k.Queue = "new"; return alias.K(k) }`, "must be set at construction"},
		{"tagged conversion", worker + `func f() alias.K { d := DTO(alias.K{Queue: queue}); return alias.K(d) }`, ""},
		{"tagged mutation", worker + `func f() alias.K { d := DTO(alias.K{Queue: queue}); d.Queue = "new_lease"; return alias.K(d) }`, "jobs.Key.Queue must be set at construction"},
		{"tagged literal", worker + `var d = DTO{Queue: "new_lease"}`, `unregistered lease queue "new_lease"`},
		{"tagged address", worker + `var ptr = &struct{ value DTO }{}`, jobAddressError},
		{"unknown tagged source", worker + `func f(k alias.K) DTO { return DTO(k) }`, "unresolved lease queue name"},
		{"typed nil", worker + `var _ any = (*alias.K)(nil)`, ""},
		{"shadowed nil", worker + `func f(nil *DTO) *alias.K { return (*alias.K)(nil) }`, "pointer conversion"},
		{"from tagged pointer", worker + `func f(k *DTO) any { return any(k) }`, "pointer conversion"},
		{"to tagged pointer", strings.Replace(worker, "package automation", "package automation\nimport \"unsafe\"", 1) +
			`func f(p unsafe.Pointer) *DTO { return (*DTO)(p) }`, "pointer conversion"},
		{"unkeyed", worker + `var bad = alias.K{"unkeyed"}`, `unregistered lease queue "unkeyed"`},
		{"embedded", worker + `func f(w *wrapper) { w.Queue = "new" }`, "must be set at construction"},
		{"address", worker + `func f(w *wrapper) { _ = &w.Queue }`, "must be set at construction"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writePackageFixture(t, root, path, tc.source)
			err := checkJobFixture(t, root, module, listed, map[string]string{"automation_deadline": "automation"})
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestServiceJobInputs(t *testing.T) {
	const module = "example.com/archguard-fixture"
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.26\n")
	writePackageFixture(t, root, "internal/data/jobs/jobs.go", `package jobs
type Key struct { Queue, ID string }
type Lease struct { Key Key; Token string }
type Store struct{}
func (*Store) claim(k Key) (*Lease, error) { lease := Lease{Key:k}; return &lease, nil }
func (*Store) Fence(ctx, tx any, lease *Lease) {}
func (Store) Claim(ctx any, k Key) {}
func (Store) ClaimTx(ctx, tx any, k Key) {}
func SettleTx(ctx, tx any, k Key) {}
`)
	const path = "internal/data/worker/worker.go"
	const worker = `package worker
import "example.com/archguard-fixture/internal/data/jobs"
import "encoding/json"
type Key = jobs.Key
type candidate struct { key Key }
var store jobs.Store
func helper(ctx any, k Key) { store.Claim(ctx, k) }
func key() Key { return Key{Queue: "run"} }
func decode(data []byte, dst any) { _ = json.Unmarshal(data, dst) }
func load(err error) (Key, error) { return Key{}, err }
`
	writePackageFixture(t, root, path, worker)
	_, listed, err := listPackages(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	const execution = "unresolved lease queue name at execution"
	for _, tc := range []struct{ name, extra, want string }{
		{"error and explicit zeros", `func bad(err error) (Key, error) { return Key{"", ""}, err }`, ""},
		{"partial value", `var _ = Key{ID: "123"}`, "unresolved lease queue name"},
		{"known literal", `func run() { var k Key; k = Key{Queue: "run"}; store.Claim(nil, k) }`, ""},
		{"direct constructor", `func run() { store.Claim(nil, key()) }`, ""},
		{"candidate", `func run(k Key) { c := candidate{key:k}; store.Claim(nil, c.key) }`, ""},
		{"candidate decoded key", `func run(data []byte) { var k Key; json.Unmarshal(data, &k); c := candidate{key:k}; store.Claim(nil, c.key) }`, jobAddressError},
		{"candidate address", `func run(data []byte) { var c candidate; decode(data, &c); store.Claim(nil, c.key) }`, jobAddressError},
		{"field scan", `func run(scan func(any)) { var c candidate; scan(&c.key.ID) }`, ""},
		{"protected field", `func run(scan func(any)) { var c candidate; scan(&c.key) }`, jobAddressError},
		{"branches", `func run(b bool) { var k Key; if b { k = Key{Queue:"run"} } else { k = Key{Queue:"run", ID:"2"} }; k2 := k; store.Claim(nil, k2) }`, ""},
		{"unknown branch", `func run(b bool) { var k Key; if b { k = Key{Queue:"run"} } else { k = Key{Queue:"unknown"} }; store.Claim(nil, k) }`, `unregistered lease queue "unknown"`},
		{"helper", `func run(k Key) { helper(nil, k) }`, ""},
		{"helper decoded key", `func run(data []byte) { var k Key; decode(data, &k); helper(nil, k) }`, jobAddressError},
		{"pointer to field", `func run(k Key) { p := &k.ID; *p = "id"; store.Claim(nil, k) }`, ""},
		{"pointer to literal", `func run(data []byte) { k := &Key{Queue:"run"}; json.Unmarshal(data, k); store.Claim(nil, *k) }`, jobAddressError},
		{"new key", `var allocated = new(Key)`, jobAddressError},
		{"new value", `var allocated = new(key())`, jobAddressError},
		{"implicit address", `var ptrs = []*Key{{Queue:"run"}}`, jobAddressError},
		{"store lease", `func run(lease jobs.Lease) { store.Fence(nil, nil, &lease) }`, ""},
		{"decoded lease", `func run(data []byte) { var lease jobs.Lease; decode(data, &lease) }`, jobAddressError},
		{"unrelated fence", `type other struct{}; func (other) Fence(l *jobs.Lease) {}; func run(lease jobs.Lease) { other{}.Fence(&lease) }`, jobAddressError},
		{"nested map value", `var allocated = new(map[string][][2]candidate)`, jobAddressError},
		{"map key", `var allocated = &map[Key]int{}`, jobAddressError},
		{"recursive", `type tree struct { children []tree; data candidate }; var root = new(tree)`, jobAddressError},
		{"unprotected recursive", `type tree struct { children []tree; id string }; var root = new(tree)`, ""},
		{"unused decoded value", `func run(data []byte) { var k Key; decode(data, &k) }`, jobAddressError},
		{"unused typed decode", `func run(fill func(*Key)) { var k Key; fill(&k) }`, jobAddressError},
		{"typed decode executed", `func run(fill func(*Key)) { k := Key{Queue:"run"}; fill(&k); store.Claim(nil, k) }`, jobAddressError},
		{"shadow", `func run(data []byte) { k := Key{Queue:"run"}; { var k Key; decode(data, &k) }; store.Claim(nil, k) }`, jobAddressError},
		{"decode", `func run(data []byte) { var k Key; json.Unmarshal(data, &k); store.Claim(nil, k) }`, jobAddressError},
		{"opaque write", `func run(data []byte) { k := Key{Queue:"run"}; decode(data, &(k)); store.ClaimTx(nil, nil, k) }`, jobAddressError},
		{"reassigned parameter", `func run(k Key) { k = key(); store.Claim(nil, k) }`, ""},
		{"function result", `func run() { k := key(); store.Claim(nil, k) }`, ""},
		{"multiple results", `func run() { k, _ := load(nil); store.Claim(nil, k) }`, ""},
		{"direct zero", `func run() { store.Claim(nil, Key{}) }`, execution},
		{"unrelated claim", `func Claim(ctx any, k Key) {}; func run() { Claim(nil, Key{}) }`, ""},
		{"implicit zero", `func run() { var k Key; store.Claim(nil, k) }`, ""},
		{"local zero", `func run() { k := Key{Queue:"", ID:""}; jobs.SettleTx(nil, nil, k) }`, ""},
		{"copied zero", `func run() { k := Key{}; copied := k; store.Claim(nil, copied) }`, ""},
		{"later initializer", `func run() { var k Key; store.Claim(nil, k); k = Key{Queue:"run"} }`, ""},
		{"conditional initializer", `func run(b bool) { var k Key; if b { k = Key{Queue:"run"} }; store.Claim(nil, k) }`, ""},
		{"loop rewrite", `func run() { k := Key{Queue:"run"}; for range 2 { store.Claim(nil, k); k = key() } }`, ""},
		{"captured rewrite", `func run() { k := Key{Queue:"run"}; use := func() { store.Claim(nil, k) }; k = key(); use() }`, ""},
		{"method value", `func run(data []byte) { claim := store.Claim; k := Key{Queue:"run"}; decode(data, &k); claim(nil, k) }`, jobAddressError},
		{"checked slice", `func run() { ks := []Key{{Queue:"run"}}; for _, k := range ks { store.Claim(nil, k) } }`, ""},
		{"slice result", `func keys() []Key { return []Key{key()} }; func run() { store.Claim(nil, keys()[0]) }`, ""},
		{"decoded slice result", `func keys(data []byte) []Key { var ks []Key; decode(data, &ks); return ks }; func run() { store.Claim(nil, keys(nil)[0]) }`, jobAddressError},
		{"slice index", `func run() { ks := []Key{{}}; store.Claim(nil, ks[0]) }`, ""},
		{"range zero", `func run() { for _, k := range []Key{{}} { store.Claim(nil, k) } }`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writePackageFixture(t, root, path, worker+tc.extra)
			err := checkJobFixture(t, root, module, listed, map[string]string{"run": "agent"})
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestServiceAttemptLockAddresses(t *testing.T) {
	const module = "example.com/archguard-fixture"
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.26\n")
	writePackageFixture(t, root, "internal/data/jobs/jobs.go", `package jobs
type Key struct { Queue string }
type Lease struct { Key Key }
`)
	writePackageFixture(t, root, "internal/data/db/db.go", `package db
func WithSavepoint(ctx, tx any, fn func() error) error { return fn() }
`)
	const path = "internal/data/agent/attempt_control.go"
	const source = `package agent
import (
	platformdb "example.com/archguard-fixture/internal/data/db"
	"example.com/archguard-fixture/internal/data/jobs"
)
type Service struct{}
type attemptLock struct { lease jobs.Lease }
func decode(any) {}
func (s *Service) lockAttempt() *attemptLock {
	a := &attemptLock{}
	return a
}
func (s *Service) controlAttempt(ctx, cmd, ref any, op func(any, *attemptLock) error) error {
	var tx any
	a := s.lockAttempt()
	next := *a
	return platformdb.WithSavepoint(ctx, tx, func() error {
		return op(tx, &next)
	})
}
`
	writePackageFixture(t, root, path, source)
	_, listed, err := listPackages(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkJobFixture(t, root, module, listed, nil); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, before, after string }{
		{"other constructor use", "return a", "decode(&attemptLock{}); return a"},
		{"other callback", "return op", "decode(&next); return op"},
		{"other copy", "return op(tx, &next)", "other := next; return op(tx, &other)"},
		{"shadowed callback", "return op", "op := func(any, *attemptLock) error { return nil }; return op"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writePackageFixture(t, root, path, strings.Replace(source, tc.before, tc.after, 1))
			if err := checkJobFixture(t, root, module, listed, nil); err == nil || !strings.Contains(err.Error(), jobAddressError) {
				t.Fatalf("expected attemptLock address rejection, got %v", err)
			}
		})
	}
}

func TestServiceFileLeaseSources(t *testing.T) {
	const module = "example.com/archguard-fixture"
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.26\n")
	writePackageFixture(t, root, "internal/data/jobs/jobs.go", `package jobs
type Key struct { Queue string }
`)
	const worker = `package files
import "database/sql"
import "example.com/archguard-fixture/internal/data/jobs"
type task struct { queue string }
type tagged struct { queue string ` + "`json:\"queue\"`" + ` }
var registered = []jobs.Key{{Queue: "file_open"}, {Queue: "file_seal"}}
func (t *task) jobKey() jobs.Key { return jobs.Key{Queue: t.queue} }
func (t *task) claim(db *sql.Tx) {
	db.QueryRowContext(nil, candidateSQL).Scan(nil,nil,nil,nil,&t.queue)
}
`
	const sql = `SELECT u.tenant_id,u.project_id,u.id,u.state,q.queue,u.object_key
 FROM file_uploads u CROSS JOIN LATERAL (SELECT CASE
 WHEN u.state='opening' THEN 'file_open'
 WHEN u.state='sealing' THEN 'file_seal' END AS queue) q WHERE q.queue IS NOT NULL`
	const fake = `SELECT u.tenant_id,u.project_id,u.id,u.state,q.queue,$$
 FROM file_uploads u CROSS JOIN LATERAL (SELECT CASE
 WHEN u.state='opening' THEN 'file_open' END AS queue) q WHERE q.queue IS NOT NULL AND true $$
 FROM file_uploads u CROSS JOIN (SELECT 'rogue_lease' AS queue) q`
	const path = "internal/data/files/worker.go"
	writePackageFixture(t, root, path, worker+"const candidateSQL = "+strconv.Quote(sql))
	_, listed, err := listPackages(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, source, extra, want string }{
		{"registered", sql, "", ""},
		{"zero task", sql, `var empty = task{queue:""}`, ""},
		{"local scan", sql, `func local(db *sql.Tx) { var t task; db.QueryRowContext(nil, candidateSQL).Scan(nil,nil,nil,nil,&t.queue); _ = t.jobKey() }`, ""},
		{"executed zero task", sql, `func run() { t := task{}; _ = t.jobKey() }`, ""},
		{"task method expression", sql, `func run(t *task, load func() *task) { t = load(); _ = (*task).jobKey(t) }`, ""},
		{"opaque task", sql, `func bad(t task, fill func(any)) { fill(&t); _ = t.jobKey() }`, jobAddressError},
		{"allocated task", sql, `var allocated = new([1]task)`, jobAddressError},
		{"task result", sql, `func run(load func() task) { t := load(); _ = t.jobKey() }`, ""},
		{"formatted", strings.NewReplacer(",", ", \n ", "=", " = ").Replace(sql), "", ""},
		{"dollar string", strings.Replace(sql, "'file_seal'", "$tag$file_seal$tag$", 1), "", ""},
		{"opaque projection", strings.Replace(sql, "u.object_key", "$$ FROM unrelated UNION SELECT 1 $$", 1), "", ""},
		{"fake case", fake, "", "unsupported candidate SQL shape"},
		{"fake receiver", sql, `type fake struct{}
func (fake) QueryRowContext(any, string) *sql.Row { return nil }
func (t *task) bad(db fake) { db.QueryRowContext(nil, candidateSQL).Scan(nil,nil,nil,nil,&t.queue) }`, "unsupported receiver"},
		{"new value", strings.Replace(sql, "file_seal", "new_lease", 1), "", `unregistered lease queue "new_lease"`},
		{"nonconstant", strings.Replace(sql, "'file_open'", "u.state", 1), "", "unresolved files.task.queue"},
		{"projection", strings.Replace(sql, "q.queue", "u.state", 1), "", "unsupported candidate SQL shape"},
		{"union", sql + " UNION SELECT * FROM other", "", "unresolved files.task.queue"},
		{"mutation", sql, `func (t *task) change() { t.queue = "other" }`, "unexpected assignment"},
		{"tagged pointer mutation", sql, `func (t *task) change() { (*tagged)(t).queue = "new_lease"; _ = t.jobKey() }`, "unexpected assignment"},
		{"tagged field", sql, `func change(t *tagged) { t.queue = "new_lease" }`, "unexpected assignment"},
		{"tagged literal", sql, `var bad = tagged{queue: "new_lease"}`, "unexpected assignment"},
		{"tagged pointer without write", sql, `func convert(t *task) *tagged { return (*tagged)(t) }`, "pointer conversion"},
		{"tagged jobKey", sql, `func (t *tagged) jobKey() jobs.Key { return jobs.Key{Queue: t.queue} }`, "unresolved lease queue name"},
		{"task literal", sql, `var bad = task{queue: "other"}`, "unresolved files.task.queue"},
		{"range", sql, `func (t *task) change() { for t.queue = range map[string]int{} {} }`, "unresolved files.task.queue"},
		{"address", sql, `func (t *task) escape() *string { return &t.queue }`, "address escapes"},
		{"other function", sql, `func (t *task) other() jobs.Key { return jobs.Key{Queue: t.queue} }`, "unresolved lease queue name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writePackageFixture(t, root, path, worker+"const candidateSQL = "+strconv.Quote(tc.source)+"\n"+tc.extra)
			err := checkJobFixture(t, root, module, listed, map[string]string{"file_open": "asset", "file_seal": "asset"})
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if err != nil && strings.Contains(err.Error(), "unresolved files.task.queue") {
				location := "worker.go:" + strconv.Itoa(strings.Count(worker, "\n")+1) + ":"
				if !strings.Contains(err.Error(), location) {
					t.Fatalf("missing candidate query location %q in %v", location, err)
				}
			}
		})
	}
}

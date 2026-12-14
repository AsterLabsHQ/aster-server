package archguard

import (
	"strings"
	"testing"
)

func TestServiceJobAddressSources(t *testing.T) {
	const module = "example.com/archguard-fixture"
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.26\n")
	writePackageFixture(t, root, "internal/data/jobs/jobs.go", `package jobs
type Key struct { Queue, ID string }
type Lease struct { Key Key }
type Store struct{}
func (Store) Fence(any) {}
func (Store) Claim(Key) {}
func Ptr[T any](v T) *T { return &v }
`)
	const path = "internal/data/worker/worker.go"
	const worker = `package worker
import "example.com/archguard-fixture/internal/data/jobs"
import "encoding/json"
type Key = jobs.Key
type candidate struct { Key *Key }
func (c *candidate) decode(b []byte) { json.Unmarshal(b, c) }
func (c candidate) read() *Key { return c.Key }
func decode[T any](b []byte) T { var v T; json.Unmarshal(b, &v); return v }
type decoder[T any] struct{}
func (decoder[T]) read(b []byte) T { var v T; json.Unmarshal(b, &v); return v }
func (decoder[T]) pass(v T) T { return v }
func alloc[T, U any](u U) *T { return new(T) }
func wrap[T any]() *T { var v T; return jobs.Ptr(v) }
func identity[T any](v T) T { return v }
var store jobs.Store
`
	writePackageFixture(t, root, path, worker)
	_, listed, err := listPackages(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, extra, want string }{
		{"decoded pointer", `func run(b []byte) { var k *Key; json.Unmarshal(b, &k); if k != nil { store.Claim(*k) } }`, jobAddressError},
		{"slice of pointers", `var list []*Key; var p = &list`, jobAddressError},
		{"pointer field", `var p = &candidate{}`, jobAddressError},
		{"map of pointers", `var p = &map[string]*Key{}`, jobAddressError},
		{"new pointer", `var p = new(*Key)`, jobAddressError},
		{"recursive pointer", `type tree struct { Next *tree; K *Key }; var p = new(tree)`, jobAddressError},
		{"ordinary pointer", `type tree struct { Next *tree; ID string }; var p = new(tree)`, ""},
		{"generic decoder", `var k = decode[jobs.Key](nil)`, jobAddressError},
		{"generic receiver", `var k = decoder[jobs.Key]{}.read(nil)`, jobAddressError},
		{"generic method expression", `var f = decoder[*Key].read`, jobAddressError},
		{"ordinary receiver", `var k = decoder[Key]{}.pass(Key{})`, ""},
		{"generic function value", `var f = decode[[]*Key]`, jobAddressError},
		{"inferred generic pointer", `var p = jobs.Ptr(Key{})`, jobAddressError},
		{"generic allocation", `var p = alloc[Key](0)`, jobAddressError},
		{"generic wrapper", `var p = wrap[Key]()`, jobAddressError},
		{"unaddressed parameter", `var p = alloc[int](Key{})`, ""},
		{"generic pass through", `var k = identity(Key{})`, ""},
		{"ordinary decoder", `var v = decode[struct{ ID string }](nil)`, ""},
		{"implicit pointer", `func run(b []byte) { var c candidate; c.decode(b) }`, jobAddressError},
		{"promoted method value", `type wrapper struct { candidate }; var w wrapper; var f = w.decode`, jobAddressError},
		{"value method", `var c candidate; var k = c.read()`, ""},
		{"lease handle", `func run(v jobs.Lease) { store.Fence(&v) }`, ""},
		{"pointer to handle", `func run(v *jobs.Lease) { store.Fence(&v) }`, jobAddressError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writePackageFixture(t, root, path, worker+tc.extra)
			err := checkJobFixture(t, root, module, listed, nil)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestServiceJobAddressExceptions(t *testing.T) {
	const module = "example.com/archguard-fixture"
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.26\n")
	writePackageFixture(t, root, "internal/data/jobs/jobs.go", `package jobs
type Key struct { Queue string }
type Lease struct { Key Key }
`)
	const agent = `package agent
import "example.com/archguard-fixture/internal/data/jobs"
type Service struct{}
type attemptLock struct { lease jobs.Lease }
func (*attemptLock) status() {}
func (s *Service) lockAttempt() *attemptLock {
	original := &attemptLock{}
	return original
}
func (s *Service) controlAttempt(apply func(any, *attemptLock) error, tx any) error {
	locked := s.lockAttempt()
	working := *locked
	working.status()
	return apply(tx, &working)
}
`
	const media = `package media
import "example.com/archguard-fixture/internal/data/jobs"
type task struct { lease *jobs.Lease }
var t = &task{}
`
	const files = `package files
type task struct { queue string }
func (*task) schedule() {}
func run(t task) { t.schedule() }
`
	for pkg, source := range map[string]string{"agent": agent, "media": media, "files": files} {
		writePackageFixture(t, root, "internal/data/"+pkg+"/worker.go", source)
	}
	_, listed, err := listPackages(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkJobFixture(t, root, module, listed, nil); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, pkg, source, before, after string }{
		{"shadowed constructor", "agent", agent, "return original", "{ original := &attemptLock{}; _ = original }; return original"},
		{"unrelated source", "agent", agent, "working := *locked", "other := locked; working := *other"},
		{"unknown lock method", "agent", agent, "status", "decode"},
		{"unknown file method", "files", files, "schedule", "decode"},
		{"exported handle", "media", media, "lease *", "Lease *"},
		{"different handle", "media", media, "*jobs.Lease", "*jobs.Key"},
		{"another field", "media", media, "*jobs.Lease", "*jobs.Lease; Key *jobs.Key"},
		{"local task", "media", media, "var t = &task{}", "func run() { type task struct { lease *jobs.Lease }; _ = &task{} }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := "internal/data/" + tc.pkg + "/worker.go"
			writePackageFixture(t, root, path, strings.ReplaceAll(tc.source, tc.before, tc.after))
			t.Cleanup(func() { writePackageFixture(t, root, path, tc.source) })
			if err := checkJobFixture(t, root, module, listed, nil); err == nil || !strings.Contains(err.Error(), jobAddressError) {
				t.Fatalf("expected address rejection, got %v", err)
			}
		})
	}
}

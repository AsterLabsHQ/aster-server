package worker

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"gopkg.in/yaml.v3"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/server/lifecycle"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

func TestBacklogServiceBoundaries(t *testing.T) {
	raw, err := os.ReadFile("../../../docs/arch/service-boundaries.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var b struct {
		Jobs  map[string]string
		Kinds map[string][]string `yaml:"job_kinds"`
	}
	if err := yaml.Unmarshal(raw, &b); err != nil {
		t.Fatal(err)
	}
	classified := make(map[string]string)
	for kind, queues := range b.Kinds {
		if kind != "backlog" && kind != "periodic" && kind != "execution" {
			t.Fatalf("unknown job kind %q", kind)
		}
		for _, name := range queues {
			if b.Jobs[name] == "" || classified[name] != "" {
				t.Fatalf("unknown or duplicate job %q", name)
			}
			classified[name] = kind
		}
	}
	for name := range b.Jobs {
		if classified[name] == "" {
			t.Errorf("unclassified job %q", name)
		}
	}
	for _, group := range backlogGroups {
		for _, name := range group.queues {
			if classified[name] != "backlog" || b.Jobs[name] != string(group.service) {
				t.Errorf("invalid or duplicate %s backlog queue %q", group.service, name)
			}
			delete(classified, name)
		}
	}
	// No unobserved backlog queues are exempt during this migration.
	for name, kind := range classified {
		if kind == "backlog" {
			t.Errorf("backlog queue %q has no collector", name)
		} else if string(nonBacklogQueues[name]) != b.Jobs[name] {
			t.Errorf("wrong or missing scheduler for %s job %q", kind, name)
		}
	}
	for name := range nonBacklogQueues {
		if classified[name] == "" {
			t.Errorf("unexpected non-backlog job %q", name)
		}
	}
}

func TestServiceQueueOwnershipBeforeSelection(t *testing.T) {
	cfg := conf.Config{Role: conf.RoleWorkItem, Worker: conf.WorkerConfig{Queues: []string{"record_import_expiry"}}}
	for _, tc := range []struct{ name, want string }{
		{"unregistered", "unknown worker queue"},
		{"workflow_upgrade", "does not belong"},
		{"member_session_expiry", "does not belong"},
		{"record_import_expiry", "duplicate worker queue"},
		{"record_import", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := Workload{Queues: []jobrunner.Queue{{Name: "record_import_expiry"}, {Name: tc.name}}}
			_, err := NewServer(cfg, nil, nil, work)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("only a periodic job was selected: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
		})
	}
}

func backlogReader(t *testing.T) (*telemetry.Provider, *sdkmetric.ManualReader) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	tel, err := telemetry.Init(t.Context(), telemetry.Config{Enabled: true}, telemetry.WithMetricReader(reader), telemetry.WithSetGlobal(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tel.Shutdown(context.Background()) })
	return tel, reader
}

func TestBacklogHandoverLifecycle(t *testing.T) {
	synctest.Test(t, testBacklogHandoverLifecycle)
}

func testBacklogHandoverLifecycle(t *testing.T) {
	const queue = "workflow_upgrade"
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var active atomic.Int32
	var readers []*sdkmetric.ManualReader
	var probes []conf.Role
	check := func(inFlight int32, owners ...conf.Role) {
		t.Helper()
		probes = nil
		// Keep polling retired readers too: a callback left behind would
		// observe the same queue again during takeover or rollback.
		for _, reader := range readers {
			err := reader.Collect(ctx, new(metricdata.ResourceMetrics))
			if err != nil && !errors.Is(err, sdkmetric.ErrReaderShutdown) {
				t.Fatal(err)
			}
		}
		if active.Load() != inFlight || !slices.Equal(probes, owners) {
			t.Fatalf("in flight = %d, collectors = %v, want %d and %v", active.Load(), probes, inFlight, owners)
		}
	}
	for _, role := range []conf.Role{conf.RoleWorkflowJobs, conf.RoleProject, conf.RoleServe} {
		cfg := conf.Config{Role: role}
		cfg.Serve.InlineWorkflowJobs = role == conf.RoleServe
		tel, reader := backlogReader(t)
		readers = append(readers, reader)
		query := func(_ context.Context, names, _ []string) ([]telemetry.WorkerBacklogSample, error) {
			if slices.Contains(names, queue) {
				probes = append(probes, role)
			}
			return nil, nil
		}
		claimed, paused, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
		job := jobrunner.Queue{Name: queue, Run: func(attempt context.Context) (bool, error) {
			if active.Add(1) != 1 {
				t.Error("overlapping attempts")
			}
			defer active.Add(-1)
			admission, cancelClaim := jobrunner.AdmissionContext(attempt)
			defer cancelClaim()
			close(claimed)
			<-admission.Done()
			close(paused)
			select {
			case <-release:
				if attempt.Err() != nil {
					t.Errorf("%s canceled the in-flight attempt", role)
				}
			case <-ctx.Done():
				return false, ctx.Err()
			}
			return true, nil // progress would trigger another claim if still admitted
		}}
		var pause func()
		var stop func() error
		var startDone chan error
		if role == conf.RoleProject {
			state := lifecycle.New(0)
			t.Cleanup(state.Cancel)
			srv, err := NewServer(cfg, state, tel, Workload{Queues: []jobrunner.Queue{job}, Backlog: query})
			if err != nil {
				t.Fatal(err)
			}
			startDone = make(chan error, 1)
			go func() { startDone <- srv.Start(ctx) }()
			pause = srv.PauseAdmission
			stop = func() error { return srv.Stop(ctx) }
		} else {
			if err := RegisterOnesBacklog(cfg, tel, query); err != nil {
				t.Fatal(err)
			}
			admission, stopClaims := context.WithCancel(ctx)
			pause = stopClaims
			stop = startQueues(admission, cfg.Worker, job)
		}
		select {
		case <-claimed:
		case <-ctx.Done():
			t.Fatalf("%s did not claim a job", role)
		}
		check(1, role)
		pause()
		select {
		case <-paused:
		case <-ctx.Done():
			t.Fatalf("%s did not stop admission", role)
		}
		// Observe Stop itself before joining Start, which could mask an
		// early return. The attempt stays blocked until release is closed.
		stopped := make(chan error, 1)
		go func() { stopped <- stop() }()
		synctest.Wait()
		select {
		case err := <-stopped:
			t.Fatalf("%s Stop returned before drain: %v", role, err)
		default:
		}
		check(1, role)
		close(release)
		if err := <-stopped; err != nil {
			t.Fatal(err)
		}
		if startDone != nil {
			if err := <-startDone; err != nil {
				t.Fatal(err)
			}
		}
		check(0, role)
		if err := tel.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		check(0)
	}
}

func TestBacklogHandover(t *testing.T) {
	ctx := t.Context()
	ones, onesReader := backlogReader(t)
	next, nextReader := backlogReader(t)
	cfg := conf.Config{Role: conf.RoleWorkflowJobs}
	cfg.Worker.MetricTenants = conf.NewSecretString("first,second")
	cfg.Worker.DisabledQueues = []string{"workflow_upgrade"}
	var calls [][]string
	query := func(ctx context.Context, names, tenants []string) ([]telemetry.WorkerBacklogSample, error) {
		if !slices.Equal(tenants, []string{"first", "second"}) {
			t.Errorf("lost tenant slot order: %v", tenants)
		}
		calls = append(calls, slices.Clone(names))
		return nil, nil
	}
	if err := RegisterOnesBacklog(cfg, ones, query); err != nil {
		t.Fatal(err)
	}
	collect := func(reader *sdkmetric.ManualReader) {
		t.Helper()
		if err := reader.Collect(ctx, new(metricdata.ResourceMetrics)); err != nil {
			t.Fatal(err)
		}
	}
	collect(onesReader)
	if len(calls) != 1 || slices.Contains(calls[0], "workflow_upgrade") || !slices.Contains(calls[0], "record_import") {
		t.Fatalf("ones probe after disable: %v", calls)
	}
	cfg.Role = conf.RoleProject
	cfg.Worker.Queues = []string{"workflow_upgrade"}
	work := Workload{Queues: []jobrunner.Queue{{Name: "workflow_upgrade"}, {Name: "work_item_type_reuse"}}, Backlog: query}
	if _, err := NewServer(cfg, nil, next, work); err != nil {
		t.Fatal(err)
	}
	collect(nextReader)
	if len(calls) != 2 || !slices.Equal(calls[1], cfg.Worker.Queues) {
		t.Fatalf("new probe ignored selection: %v", calls)
	}
	cfg.Role = conf.RoleWorkItem
	if _, err := NewServer(cfg, nil, next, work); err == nil {
		t.Fatal("wrong service accepted the project queue")
	}
	cfg.Role = conf.RoleProject
	work.Backlog = nil
	if _, err := NewServer(cfg, nil, next, work); err == nil {
		t.Fatal("observable queue accepted without a probe")
	}

	// Roll back to inline workflow jobs only after the new owner has stopped.
	if err := next.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	cfg.Role = conf.RoleServe
	cfg.Serve.InlineWorkflowJobs = true
	cfg.Worker.DisabledQueues = nil
	cfg.Worker.Queues = nil
	inline, inlineReader := backlogReader(t)
	if err := RegisterOnesBacklog(cfg, inline, query); err != nil {
		t.Fatal(err)
	}
	collect(inlineReader)
	if len(calls) != 3 || !slices.Contains(calls[2], "workflow_upgrade") || slices.Contains(calls[2], "automation_event") {
		t.Fatalf("incorrect inline queues after rollback: %v", calls)
	}
	cfg.Worker.DisabledQueues = calls[2]
	if err := RegisterOnesBacklog(cfg, inline, nil); err != nil {
		t.Fatalf("disabled workload still requires a probe: %v", err)
	}
}

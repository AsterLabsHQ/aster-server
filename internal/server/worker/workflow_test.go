package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/AsterLabsHQ/aster-server/internal/biz/workflow"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

func TestWorkflowJobsMode(t *testing.T) {
	for _, test := range []struct {
		value   string
		inline  bool
		invalid bool
	}{
		{"", true, false},
		{"inline", true, false},
		{"external", false, false},
		{"disabled", false, true},
	} {
		inline, err := conf.ParseWorkflowJobsInline(test.value)
		if inline != test.inline || (err != nil) != test.invalid {
			t.Errorf("workflow job mode %q returned inline=%t, err=%v", test.value, inline, err)
		}
	}
}

type observedWorkflowJobs struct {
	started chan string
	stopped chan string
}

func (jobs observedWorkflowJobs) RunNextCrossProjectNodeStart(ctx context.Context) (bool, error) {
	return jobs.observe(ctx, "cross-project")
}

func (jobs observedWorkflowJobs) RunNextCrossSpaceSync(ctx context.Context) (bool, error) {
	return jobs.observe(ctx, "cross-space")
}

func (jobs observedWorkflowJobs) RunNextProjectWorkflowUpgrade(ctx context.Context) (bool, error) {
	return jobs.observe(ctx, "workflow-upgrade")
}

func (jobs observedWorkflowJobs) RunNextWorkItemTypeReuse(ctx context.Context) (bool, error) {
	return jobs.observe(ctx, "type-reuse")
}

func (jobs observedWorkflowJobs) RunNextRecordImport(ctx context.Context) (bool, error) {
	return jobs.observe(ctx, "record-import")
}

func (jobs observedWorkflowJobs) RunNextRecordNodeIntent(ctx context.Context) (bool, error) {
	return jobs.observe(ctx, "node-intent")
}

func (jobs observedWorkflowJobs) RunNextRecordExport(ctx context.Context) (bool, error) {
	return jobs.observe(ctx, "record-export")
}

func (jobs observedWorkflowJobs) RunNextRecordBatch(ctx context.Context) (bool, error) {
	return jobs.observe(ctx, "record-batch")
}

func (jobs observedWorkflowJobs) CleanupExpiredRecordBatches(context.Context) (int64, error) {
	return 0, nil
}

func (jobs observedWorkflowJobs) CleanupExpiredRecordExports(context.Context) (int64, error) {
	return 0, nil
}

func (jobs observedWorkflowJobs) CleanupExpiredRecordImports(context.Context) (int64, error) {
	return 0, nil
}

func (jobs observedWorkflowJobs) CleanupExpiredMemberSessions(context.Context) (int64, error) {
	return 0, nil
}
func (jobs observedWorkflowJobs) CleanupExpiredAgentRuns(context.Context) (int64, error) {
	return 0, nil
}

func (jobs observedWorkflowJobs) RunNextStatusSpanBackfill(ctx context.Context) (bool, error) {
	return jobs.observe(ctx, "status-span-backfill")
}

func (jobs observedWorkflowJobs) observe(ctx context.Context, name string) (bool, error) {
	jobs.started <- name
	<-ctx.Done()
	jobs.stopped <- name
	return false, ctx.Err()
}

func TestWorkflowHandoffDoesNotStartDisabledQueues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		jobs := observedWorkflowJobs{started: make(chan string, 8), stopped: make(chan string, 8)}
		start := NewWorkflowRunner(conf.WorkerConfig{DisabledQueues: []string{"workflow_upgrade", "record_import"}}, workflow.Workers{
			Planning: jobs, CrossSpace: jobs, Definition: jobs, ImportExport: jobs, Exports: jobs, Batches: jobs, NodeCompletion: jobs, Identity: jobs, Agent: jobs,
		})
		stop := start(t.Context())
		synctest.Wait()
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		close(jobs.started)
		seen := map[string]bool{}
		for name := range jobs.started {
			seen[name] = true
		}
		if len(seen) != 6 || seen["workflow-upgrade"] || seen["record-import"] {
			t.Fatalf("unexpected workflow jobs after handoff: %v", seen)
		}
	})
}

func TestLegacyQueuesReturnTimeoutForInFlightWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		release := make(chan struct{})
		defer close(release)
		done := make(chan error, 1)
		go func() {
			done <- RunQueues(ctx, conf.WorkerConfig{ShutdownTimeout: time.Second, DisabledQueues: []string{"file_open"}},
				jobrunner.Queue{Name: "file_open", Run: func(context.Context) (bool, error) {
					t.Error("disabled queue polled")
					return false, nil
				}},
				jobrunner.Queue{Name: "file_gc", Run: func(context.Context) (bool, error) {
					<-release
					return false, nil
				}})
		}()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, ErrDrainTimeout) {
			t.Fatalf("expected drain timeout, got %v", err)
		}
	})
}

func TestLegacyFileQueuesRetainRoleShutdownBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stop := startQueues(t.Context(), conf.WorkerConfig{AttemptTimeout: 11 * time.Minute},
			jobrunner.Queue{Name: "file_verify", AttemptTimeout: 7 * 24 * time.Hour, Run: func(ctx context.Context) (bool, error) {
				<-ctx.Done()
				return false, nil
			}})
		synctest.Wait()
		start := time.Now()
		if err := stop(); err != nil || time.Since(start) != 11*time.Minute {
			t.Fatalf("legacy file worker stopped after %v with %v", time.Since(start), err)
		}
	})
}

func TestWorkflowJobsStopJoinsAllWorkers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	jobs := observedWorkflowJobs{started: make(chan string, 8), stopped: make(chan string, 8)}
	start := NewWorkflowRunner(conf.WorkerConfig{ShutdownTimeout: time.Second}, workflow.Workers{
		Planning: jobs, CrossSpace: jobs, Definition: jobs, ImportExport: jobs, Exports: jobs, Batches: jobs, NodeCompletion: jobs, Identity: jobs, Agent: jobs,
	})
	stop := start(ctx)
	defer stop()
	started := map[string]bool{}
	for range 8 {
		select {
		case name := <-jobs.started:
			started[name] = true
		case <-ctx.Done():
			t.Fatal("timed out starting workflow workers")
		}
	}
	if !started["cross-project"] || !started["cross-space"] || !started["workflow-upgrade"] || !started["type-reuse"] || !started["record-import"] || !started["node-intent"] {
		t.Fatalf("unexpected workflow workers: %v", started)
	}

	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if len(jobs.stopped) != 8 {
		t.Fatal("stop returned before all workflow workers exited")
	}
}

func TestProjectRecordWorkerEmitsTelemetryMetricsAndSpans(t *testing.T) {
	prevTP := otel.GetTracerProvider()
	prevMP := otel.GetMeterProvider()
	prevProp := otel.GetTextMapPropagator()
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetMeterProvider(prevMP)
		otel.SetTextMapPropagator(prevProp)
	})

	reader := sdkmetric.NewManualReader()
	recorder := tracetest.NewSpanRecorder()
	cfg := telemetry.DefaultConfig()
	cfg.Enabled = true
	provider, err := telemetry.Init(t.Context(), cfg,
		telemetry.WithMetricReader(reader),
		telemetry.WithSpanProcessor(recorder),
	)
	if err != nil {
		t.Fatalf("telemetry.Init failed: %v", err)
	}
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })

	ctx, cancel := context.WithCancel(t.Context())
	var calls atomic.Int32
	group := jobrunner.Start(ctx, jobrunner.RunnerConfig{}, jobrunner.Queue{Name: "record_import", Run: func(context.Context) (bool, error) {
		n := calls.Add(1)
		if n == 1 {
			return true, nil
		}
		cancel()
		return false, errors.New("transient worker error")
	}})
	group.Wait()

	if len(recorder.Ended()) < 2 {
		t.Fatalf("expected at least 2 worker spans, got %d", len(recorder.Ended()))
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	var sawRuns, sawDuration bool
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch m.Name {
			case "ones.worker.runs":
				sawRuns = true
			case "ones.worker.execution.duration":
				sawDuration = true
			}
		}
	}
	if !sawRuns || !sawDuration {
		t.Fatalf("missing workflow worker telemetry metrics: runs=%t duration=%t", sawRuns, sawDuration)
	}
}

func TestWorkflowRunnerStartsStatusSpanBackfillWhenConfigured(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	jobs := observedWorkflowJobs{started: make(chan string, 9), stopped: make(chan string, 9)}
	start := NewWorkflowRunner(conf.WorkerConfig{ShutdownTimeout: time.Second}, workflow.Workers{
		Planning: jobs, CrossSpace: jobs, Definition: jobs, ImportExport: jobs, Exports: jobs, Batches: jobs, NodeCompletion: jobs, Identity: jobs, Agent: jobs, StatusSpans: jobs,
	})
	stop := start(ctx)
	defer stop()
	started := map[string]bool{}
	for range 9 {
		select {
		case name := <-jobs.started:
			started[name] = true
		case <-ctx.Done():
			t.Fatal("timed out starting workflow workers with status span backfill")
		}
	}
	if !started["status-span-backfill"] {
		t.Fatalf("status-span-backfill did not start: %v", started)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if len(jobs.stopped) != 9 {
		t.Fatalf("stopped %d workers, want 9", len(jobs.stopped))
	}
}

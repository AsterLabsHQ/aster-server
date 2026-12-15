package worker

import (
	"context"
	"os"
	"slices"
	"testing"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"gopkg.in/yaml.v3"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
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

func TestBacklogHandoff(t *testing.T) {
	ctx := t.Context()
	old, oldReader := backlogReader(t)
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
	if err := RegisterLegacyBacklog(cfg, old, query); err != nil {
		t.Fatal(err)
	}
	collect := func(reader *sdkmetric.ManualReader) {
		t.Helper()
		if err := reader.Collect(ctx, new(metricdata.ResourceMetrics)); err != nil {
			t.Fatal(err)
		}
	}
	collect(oldReader)
	if len(calls) != 1 || slices.Contains(calls[0], "workflow_upgrade") || !slices.Contains(calls[0], "record_import") {
		t.Fatalf("old probe after disable: %v", calls)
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
	if err := RegisterLegacyBacklog(cfg, inline, query); err != nil {
		t.Fatal(err)
	}
	collect(inlineReader)
	if len(calls) != 3 || !slices.Contains(calls[2], "workflow_upgrade") || slices.Contains(calls[2], "automation_event") {
		t.Fatalf("incorrect inline queues after rollback: %v", calls)
	}
	cfg.Worker.DisabledQueues = calls[2]
	if err := RegisterLegacyBacklog(cfg, inline, nil); err != nil {
		t.Fatalf("disabled workload still requires a probe: %v", err)
	}
}

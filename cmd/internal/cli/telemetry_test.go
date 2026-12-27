package cli

import (
	"context"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/data"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestMain(m *testing.M) { os.Exit(pgfixture.Run(m)) }

func TestSharedBacklogUpgradeOnPostgres(t *testing.T) {
	ctx := t.Context()
	trace := new(pgfixture.QueryTrace)
	db := pgfixture.OpenWithTracer(t, ctx, trace)
	tx := data.NewTxManager(db)
	resources := &data.Resources{DB: db, Tx: tx, Events: outbox.NewService(tx)}
	workflowQueues := []string{"cross_project_node_start", "cross_space_sync", "invitation_roles", "record_batch", "record_export", "record_import", "record_node_intent", "work_item_status_spans", "work_item_type_reuse"}
	for _, tc := range []struct {
		role   conf.Role
		inline bool
		queues []string
	}{
		{conf.RoleServe, false, nil},
		{conf.RoleServe, true, workflowQueues},
		{conf.RoleProjectEvents, false, nil},
		{conf.RoleMediaJobs, false, nil},
		{conf.RoleRelayEvents, false, []string{"inbox_quarantine", "relay"}},
		{conf.RoleRelayMessages, false, nil},
		{conf.RoleWorkflowJobs, false, workflowQueues},
		{conf.RoleAutomation, false, []string{"automation_collection", "automation_deadline", "automation_dwell", "automation_event", "automation_metric_digest", "automation_recurring_deadline"}},
		{conf.RoleFileJobs, false, []string{"file_expire", "file_gc", "file_open", "file_reconcile", "file_seal", "file_verify"}},
		{conf.RoleDeliverEvents, false, []string{"notification_channel_delivery", "webhook_delivery"}},
	} {
		name := string(tc.role)
		if tc.inline {
			name += "-inline"
		}
		t.Run(name, func(t *testing.T) {
			reader := sdkmetric.NewManualReader()
			tel, err := telemetry.Init(ctx, telemetry.Config{Enabled: true}, telemetry.WithMetricReader(reader), telemetry.WithSetGlobal(false))
			if err != nil {
				t.Fatal(err)
			}
			defer tel.Shutdown(context.Background())
			cfg := conf.Config{Role: tc.role, Worker: conf.WorkerConfig{DisabledQueues: []string{"workflow_upgrade"}, MetricTenants: conf.NewSecretString("demo")}}
			cfg.Serve.InlineWorkflowJobs = tc.inline
			if err := registerBacklogObservers(tel, resources, cfg); err != nil {
				t.Fatal(err)
			}
			var rm metricdata.ResourceMetrics
			statements, err := trace.Capture(func() error { return reader.Collect(ctx, &rm) })
			if err != nil {
				t.Fatal(err)
			}
			for _, stmt := range statements {
				if len(tc.queues) == 0 || strings.Contains(stmt.SQL, "project_workflow_upgrade_jobs") {
					t.Fatalf("unexpected query after handoff: %s", stmt.SQL)
				}
			}
			seen := map[string]bool{}
			for _, scope := range rm.ScopeMetrics {
				for _, metric := range scope.Metrics {
					if gauge, ok := metric.Data.(metricdata.Gauge[int64]); ok {
						for _, point := range gauge.DataPoints {
							q, _ := point.Attributes.Value(telemetry.AttrQueue)
							seen[q.AsString()] = true
						}
					}
				}
			}
			if got := slices.Sorted(maps.Keys(seen)); !slices.Equal(got, tc.queues) {
				t.Fatalf("observed %v, want %v", got, tc.queues)
			}
		})
	}
}

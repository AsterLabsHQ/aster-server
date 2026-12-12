package telemetry

import (
	"context"
	"errors"
	"slices"
	"strconv"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// WorkerBacklogSample carries a queue state count. Only queued samples carry age.
type WorkerBacklogSample struct {
	Queue               string
	State               string
	Count               int64
	OldestDueAgeSeconds float64
	TenantSlot          int // 0 is global, 1..16 follow configured order, -1 collects other tenants.
}

type WorkerBacklogProbe func(context.Context) ([]WorkerBacklogSample, error)

func (p *Provider) RegisterWorkerBacklogObserver(probe WorkerBacklogProbe) error {
	if probe == nil {
		return errors.New("telemetry: nil WorkerBacklogProbe")
	}
	if !p.MetricsEnabled() {
		return nil
	}
	meter := p.MeterProvider().Meter(workerInstrumentationScope)
	count, err := meter.Int64ObservableGauge("ones.worker.backlog.count",
		metric.WithDescription("Background work and delivery counts by logical queue and persisted state."),
		metric.WithUnit("{job}"))
	if err != nil {
		return err
	}
	tenantCount, err := meter.Int64ObservableGauge("ones.worker.tenant.backlog.count",
		metric.WithDescription("Background work by configured tenant slot, queue and persisted state."), metric.WithUnit("{job}"))
	if err != nil {
		return err
	}
	age, err := meter.Float64ObservableGauge("ones.worker.backlog.oldest_due_age_seconds",
		metric.WithDescription("Seconds since the oldest unfinished job became due."), metric.WithUnit("s"))
	if err != nil {
		return err
	}
	tenantAge, err := meter.Float64ObservableGauge("ones.worker.tenant.backlog.oldest_due_age_seconds",
		metric.WithDescription("Seconds since the oldest unfinished job became due by configured tenant slot."), metric.WithUnit("s"))
	if err != nil {
		return err
	}
	registration, err := meter.RegisterCallback(func(ctx context.Context, observer metric.Observer) error {
		probeCtx, cancel := context.WithTimeout(ctx, backlogProbeTimeout)
		defer cancel()
		samples, err := probe(probeCtx)
		if err != nil {
			return nil
		}
		for _, sample := range samples {
			if !observedWorkerQueue(sample.Queue) || sample.TenantSlot < -1 || sample.TenantSlot > 16 {
				continue
			}
			countGauge, ageGauge := count, age
			attrs := []attribute.KeyValue{attribute.String(AttrQueue, sample.Queue)}
			if sample.TenantSlot != 0 {
				countGauge, ageGauge = tenantCount, tenantAge
				slot := strconv.Itoa(sample.TenantSlot)
				if sample.TenantSlot == -1 {
					slot = "other"
				}
				attrs = append(attrs, attribute.String("tenant_slot", slot))
			}
			if sample.State == "queued" {
				observer.ObserveFloat64(ageGauge, max(0, sample.OldestDueAgeSeconds), metric.WithAttributes(attrs...))
			}
			attrs = append(attrs, attribute.String(AttrOutcome, SanitizeLabel(sample.State, "unknown")))
			observer.ObserveInt64(countGauge, sample.Count, metric.WithAttributes(SanitizeMetricAttributes(attrs...)...))
		}
		return nil
	}, count, age, tenantCount, tenantAge)
	if err == nil {
		p.trackRegistration(registration)
	}
	return err
}

// WorkerBacklogQueues is the complete set of queues, including idle ones.
func WorkerBacklogQueues() []string {
	return []string{"file_open", "file_seal", "file_verify", "file_expire", "file_gc", "file_reconcile", "media_process", "media_cleanup",
		"automation_event", "automation_deadline", "automation_recurring_deadline", "automation_dwell",
		"automation_collection", "automation_metric_digest", "workflow_upgrade", "record_node_intent", "cross_space_sync",
		"cross_project_node_start", "work_item_type_reuse", "record_import", "webhook_delivery", "notification_channel_delivery"}
}

func observedWorkerQueue(name string) bool {
	return slices.Contains(WorkerBacklogQueues(), name)
}

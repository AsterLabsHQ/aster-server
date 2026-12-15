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

// RegisterWorkerBacklogObserver accepts only the static queues selected by the
// worker. A probe cannot introduce additional dimensions from database rows.
func (p *Provider) RegisterWorkerBacklogObserver(queues []string, probe WorkerBacklogProbe) error {
	if probe == nil {
		return errors.New("telemetry: nil WorkerBacklogProbe")
	}
	queues = slices.Clone(queues)
	for i, queue := range queues {
		if !safeLabelValueMask.MatchString(queue) || slices.Contains(queues[:i], queue) {
			return errors.New("telemetry: invalid or duplicate backlog queue")
		}
		if err := ValidateMetricAttributes(attribute.String(AttrQueue, queue)); err != nil {
			return err
		}
	}
	if len(queues) == 0 || !p.MetricsEnabled() {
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
			if !slices.Contains(queues, sample.Queue) || sample.TenantSlot < -1 || sample.TenantSlot > 16 {
				continue
			}
			switch sample.State {
			case "queued", "running", "retry_pending", "dead_letter", "circuit_open":
			default:
				continue
			}
			countGauge, ageGauge := count, age
			attrs := []attribute.KeyValue{p.backlogDatabase, attribute.String(AttrQueue, sample.Queue)}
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
			attrs = append(attrs, attribute.String(AttrOutcome, sample.State))
			observer.ObserveInt64(countGauge, sample.Count, metric.WithAttributes(attrs...))
		}
		return nil
	}, count, age, tenantCount, tenantAge)
	if err == nil {
		p.trackRegistration(registration)
	}
	return err
}

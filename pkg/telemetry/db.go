package telemetry

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const dbInstrumentationScope = "github.com/AsterLabsHQ/aster-server/pkg/telemetry/db"

// RegisterDBStats registers periodic observable gauges/counters exposing
// sql.DBStats connection pool telemetry without executing any SQL statements.
func RegisterDBStats(mp metric.MeterProvider, conn *sql.DB, poolName string) (metric.Registration, error) {
	if conn == nil {
		return nil, errors.New("telemetry: nil *sql.DB")
	}
	if mp == nil {
		mp = otel.GetMeterProvider()
	}
	poolLabel := SanitizeLabel(poolName, "primary")
	meter := mp.Meter(dbInstrumentationScope)

	connections, err := meter.Int64ObservableGauge(
		"ones.db.pool.connections",
		metric.WithDescription("Current number of database connections by pool and state (open, in_use, idle)."),
		metric.WithUnit("{connection}"),
	)
	if err != nil {
		return nil, err
	}
	maxOpen, err := meter.Int64ObservableGauge(
		"ones.db.pool.max_open",
		metric.WithDescription("Configured maximum open database connections for the pool."),
		metric.WithUnit("{connection}"),
	)
	if err != nil {
		return nil, err
	}
	waitCount, err := meter.Int64ObservableCounter(
		"ones.db.pool.wait_count",
		metric.WithDescription("Cumulative count of database connections waited for."),
		metric.WithUnit("{wait}"),
	)
	if err != nil {
		return nil, err
	}
	waitDurationMS, err := meter.Float64ObservableCounter(
		"ones.db.pool.wait_duration_ms",
		metric.WithDescription("Cumulative time spent waiting for a database connection in milliseconds."),
		metric.WithUnit("ms"),
	)
	if err != nil {
		return nil, err
	}

	poolOpt := metric.WithAttributes(SanitizeMetricAttributes(attribute.String(AttrPool, poolLabel))...)
	openOpt := metric.WithAttributes(SanitizeMetricAttributes(attribute.String(AttrPool, poolLabel), attribute.String(AttrState, "open"))...)
	inUseOpt := metric.WithAttributes(SanitizeMetricAttributes(attribute.String(AttrPool, poolLabel), attribute.String(AttrState, "in_use"))...)
	idleOpt := metric.WithAttributes(SanitizeMetricAttributes(attribute.String(AttrPool, poolLabel), attribute.String(AttrState, "idle"))...)

	return meter.RegisterCallback(
		func(_ context.Context, observer metric.Observer) error {
			stats := conn.Stats()
			observer.ObserveInt64(connections, int64(stats.OpenConnections), openOpt)
			observer.ObserveInt64(connections, int64(stats.InUse), inUseOpt)
			observer.ObserveInt64(connections, int64(stats.Idle), idleOpt)
			observer.ObserveInt64(maxOpen, int64(stats.MaxOpenConnections), poolOpt)
			observer.ObserveInt64(waitCount, stats.WaitCount, poolOpt)
			observer.ObserveFloat64(waitDurationMS, float64(stats.WaitDuration)/float64(time.Millisecond), poolOpt)
			return nil
		},
		connections, maxOpen, waitCount, waitDurationMS,
	)
}

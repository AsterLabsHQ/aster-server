package tlsidentity

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

type instruments struct {
	active       metric.Int64UpDownCounter
	handshakes   metric.Int64Counter
	reloads      metric.Int64Counter
	registration metric.Registration
}

func (l *Loader) registerMetrics(p *telemetry.Provider) error {
	meter := p.MeterProvider().Meter("github.com/AsterLabsHQ/aster-server/pkg/tlsidentity")
	var err error
	m := &l.metrics
	m.active, err = meter.Int64UpDownCounter("ones.tls.connections.active", metric.WithUnit("{connection}"))
	if err != nil {
		return err
	}
	// Short connections can open and close between two collections of the
	// active count. A root is unused only once both series stop changing.
	m.handshakes, err = meter.Int64Counter("ones.tls.handshakes", metric.WithUnit("{handshake}"))
	if err != nil {
		return err
	}
	m.reloads, err = meter.Int64Counter("ones.tls.reloads")
	if err != nil {
		return err
	}
	expiry, err := meter.Float64ObservableGauge("ones.tls.certificate.expires_in", metric.WithUnit("s"))
	if err != nil {
		return err
	}
	roots, err := meter.Int64ObservableGauge("ones.tls.roots.loaded")
	if err != nil {
		return err
	}
	m.registration, err = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		if s := l.current.Load(); s != nil {
			o.ObserveFloat64(expiry, s.notAfter.Sub(l.cfg.Now()).Seconds())
			for _, fp := range s.fingerprints {
				o.ObserveInt64(roots, 1, metric.WithAttributes(attribute.String("root_fingerprint", fp)))
			}
		}
		return nil
	}, expiry, roots)
	return err
}

func (m instruments) unregister() { _ = m.registration.Unregister() }

func (m instruments) reload(outcome, reason string) {
	m.reloads.Add(context.Background(), 1, metric.WithAttributes(
		attribute.String(telemetry.AttrOutcome, outcome), attribute.String(telemetry.AttrReason, reason)))
}

type labels struct {
	direction, transport, local, peer string
}

func (tags labels) attributes() metric.MeasurementOption {
	return metric.WithAttributes(
		attribute.String("direction", tags.direction), attribute.String("transport", tags.transport),
		attribute.String("local_root", tags.local), attribute.String("peer_root", tags.peer))
}

func (m instruments) connection(delta int64, tags labels) {
	m.active.Add(context.Background(), delta, tags.attributes())
}

func (m instruments) handshake(tags labels) {
	m.handshakes.Add(context.Background(), 1, tags.attributes())
}

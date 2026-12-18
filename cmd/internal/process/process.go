// Package process provides startup utilities that require no application storage.
package process

import (
	"context"
	"io"
	"log/slog"
	"time"

	"github.com/go-kratos/kratos/v3"
	"github.com/go-kratos/kratos/v3/log"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/server/lifecycle"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

// NewLogger preserves the JSON log contract and adds Kratos context attributes.
// Access logs supply their own trace fields, so no additional extractor is needed.
func NewLogger(output io.Writer) *slog.Logger {
	return log.NewLogger(
		slog.NewJSONHandler(output, nil),
		log.WithFilter(log.FilterKey("password", "token", "authorization", "secret", "dsn")),
	).With("service", "ones")
}

func telemetryConfigFromPlatform(role string, cfg conf.TelemetryConfig) telemetry.Config {
	return telemetry.Config{
		Enabled:             cfg.Enabled,
		ServiceName:         cfg.ServiceName,
		ServiceRole:         role,
		BacklogDatabase:     cfg.BacklogDatabase,
		OTLPEndpoint:        cfg.OTLPEndpoint,
		OTLPTracesEndpoint:  cfg.OTLPTracesEndpoint,
		OTLPMetricsEndpoint: cfg.OTLPMetricsEndpoint,
		Headers:             cfg.Headers.Value(),
		Insecure:            cfg.Insecure,
		MetricInterval:      cfg.MetricInterval,
		SampleRatio:         cfg.SampleRatio,
		SlowQueryThreshold:  cfg.SlowQueryThreshold,
	}
}

func StartTelemetry(processContext context.Context, cfg conf.Config) (*telemetry.Provider, func(), error) {
	return startTelemetry(processContext, string(cfg.Role), cfg.Telemetry)
}

func startTelemetry(ctx context.Context, role string, cfg conf.TelemetryConfig) (*telemetry.Provider, func(), error) {
	tel, err := telemetry.Init(ctx, telemetryConfigFromPlatform(role, cfg))
	if err != nil {
		return nil, nil, err
	}
	return tel, telemetryCleanup(tel.Shutdown), nil
}

func telemetryCleanup(shutdown func(context.Context) error) func() {
	return func() {
		shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelShutdown()
		if err := shutdown(shutdownCtx); err != nil {
			attrs := []slog.Attr{slog.String("event", "telemetry.shutdown_failed")}
			attrs = append(attrs, telemetry.ErrorLogAttrs(err)...)
			log.LogAttrs(shutdownCtx, slog.LevelWarn, "telemetry shutdown failed", attrs...)
		}
	}
}

// Runtime contains the common process dependencies. Only the domain service
// injectors use Telemetry to register their database pools.
type Runtime struct {
	Startup   context.Context
	Config    conf.Config
	Logger    *slog.Logger
	Telemetry *telemetry.Provider
	Lifecycle *lifecycle.State
}

type AppBuilder func(*Runtime) (*kratos.App, func(), error)

// StartupHint exposes static recovery advice without logging raw errors.
func StartupHint(err error) []slog.Attr {
	if e, ok := err.(interface{ StartupHint() string }); ok {
		if hint := e.StartupHint(); hint != "" {
			return []slog.Attr{slog.String("hint", hint)}
		}
	}
	return nil
}

func logHTTPFailure(logger *slog.Logger, role conf.Role, message string, err error) {
	attrs := []slog.Attr{slog.String("role", string(role))}
	attrs = append(attrs, telemetry.ErrorLogAttrs(err, StartupHint)...)
	logger.LogAttrs(context.Background(), slog.LevelError, message, attrs...)
}

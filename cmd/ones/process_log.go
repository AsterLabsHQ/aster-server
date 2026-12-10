package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/twmb/franz-go/pkg/kerr"

	platformconfig "ones.local/backend/internal/platform/config"
	"ones.local/backend/internal/platform/schema"
)

// operatorInputError carries a static message approved for the process log.
type operatorInputError string

func (e operatorInputError) Error() string { return string(e) }

type processFailure struct {
	operation string
	cause     error
}

func (e processFailure) Error() string { return e.operation + ": " + e.cause.Error() }
func (e processFailure) Unwrap() error { return e.cause }

func logProcessFailure(err error) {
	var input operatorInputError
	if errors.As(err, &input) {
		slog.Error("invalid command or configuration", "event", "process.failed", "error_code", "invalid_configuration", "detail", string(input))
		return
	}
	var configErr *platformconfig.ValidationError
	if errors.As(err, &configErr) {
		attrs := []slog.Attr{
			slog.String("event", "process.failed"),
			slog.String("error_code", "invalid_configuration"),
			slog.String("detail", configErr.Error()),
		}
		if configErr.Role != "" {
			attrs = append(attrs, slog.String("role", string(configErr.Role)))
		}
		slog.LogAttrs(context.Background(), slog.LevelError, "invalid command or configuration", attrs...)
		return
	}
	attrs := []slog.Attr{slog.String("event", "process.failed")}
	var failure processFailure
	if errors.As(err, &failure) {
		attrs = append(attrs, slog.String("operation", failure.operation))
		err = failure.cause
	}
	var postgres *pgconn.PgError
	var kafka *kerr.Error
	var schema schema.RuntimeSchemaError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		attrs = append(attrs, slog.String("error_code", "timeout"))
	case errors.Is(err, context.Canceled):
		attrs = append(attrs, slog.String("error_code", "cancelled"))
	case errors.As(err, &schema):
		attrs = append(attrs, slog.String("error_code", "runtime_schema_not_ready"), slog.String("reason", string(schema)))
	case errors.As(err, &postgres):
		attrs = append(attrs, slog.String("error_code", "postgres"), slog.String("sqlstate", postgres.Code))
	case errors.As(err, &kafka):
		attrs = append(attrs, slog.String("error_code", "kafka"), slog.Int("kafka_error_code", int(kafka.Code)))
	default:
		attrs = append(attrs, slog.String("error_code", "unexpected"), slog.String("error_type", fmt.Sprintf("%T", err)))
	}
	slog.LogAttrs(context.Background(), slog.LevelError, "process stopped", attrs...)
}

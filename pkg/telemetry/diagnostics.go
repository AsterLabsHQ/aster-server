package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// ErrorLogAttrs returns diagnostic fields without error messages or query text.
func ErrorLogAttrs(err error) []slog.Attr {
	if err == nil {
		return nil
	}
	return appendErrorDiagnostics([]slog.Attr{slog.String("error_type", fmt.Sprintf("%T", err))}, err)
}

// PanicLogAttrs captures the stack during recovery and leaves error_type to the caller.
func PanicLogAttrs(value any) []slog.Attr {
	attrs := []slog.Attr{
		slog.String("panic_type", fmt.Sprintf("%T", value)),
		slog.String("stack", panicStack()),
	}
	if err, ok := value.(error); ok {
		attrs = appendErrorDiagnostics(attrs, err)
	}
	return attrs
}

// appendErrorDiagnostics drops the derived fields when a faulty Unwrap, Is or As
// method panics, so that inspecting an error never breaks failure logging.
func appendErrorDiagnostics(attrs []slog.Attr, err error) (result []slog.Attr) {
	attrs = slices.Clip(attrs)
	defer func() {
		if recover() != nil {
			result = append(attrs, slog.String("error_chain", "[uninspectable]"))
		}
	}()
	derived := append(attrs, slog.String("error_chain", errorTypeChain(err)))
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		derived = append(derived, slog.String("error_class", "timeout"))
	case errors.Is(err, context.Canceled):
		derived = append(derived, slog.String("error_class", "cancelled"))
	}
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg == nil {
		return derived
	}
	for _, field := range []slog.Attr{
		slog.String("sqlstate", pg.Code),
		slog.String("pg_severity", pg.SeverityUnlocalized),
		slog.String("pg_schema", pg.SchemaName),
		slog.String("pg_table", pg.TableName),
		slog.String("pg_column", pg.ColumnName),
		slog.String("pg_constraint", pg.ConstraintName),
		slog.String("pg_routine", pg.Routine),
	} {
		if field.Value.String() != "" {
			derived = append(derived, field)
		}
	}
	return derived
}

func errorTypeChain(err error) string {
	const limit = 8
	types := make([]string, 0, limit+1)
	var visit func(error) bool
	visit = func(err error) bool {
		if err == nil {
			return true
		}
		if len(types) == limit {
			return false
		}
		types = append(types, fmt.Sprintf("%T", err))
		switch wrapped := err.(type) {
		case interface{ Unwrap() error }:
			return visit(wrapped.Unwrap())
		case interface{ Unwrap() []error }:
			for _, child := range wrapped.Unwrap() {
				if !visit(child) {
					return false
				}
			}
		}
		return true
	}
	if !visit(err) {
		types = append(types, "[truncated]")
	}
	return strings.Join(types, " -> ")
}

const (
	panicStackFrames = 64
	panicStackBytes  = 16 << 10
)

// panicStack skips runtime.Callers, itself and PanicLogAttrs. Called from a
// deferred recover, the frames still include the function that panicked.
func panicStack() string {
	pcs := make([]uintptr, panicStackFrames+1)
	return formatStack(pcs[:runtime.Callers(3, pcs)], panicStackFrames, panicStackBytes)
}

// formatStack lists functions and source lines only. Unlike debug.Stack it
// never prints argument words, which may hold request data.
func formatStack(pcs []uintptr, maxFrames, maxBytes int) string {
	const marker = "[truncated]\n"
	if len(pcs) == 0 {
		return ""
	}
	var stack strings.Builder
	frames := runtime.CallersFrames(pcs)
	for count := 0; ; count++ {
		frame, more := frames.Next()
		entry := fmt.Sprintf("%s\n\t%s:%d\n", frame.Function, frame.File, frame.Line)
		if count == maxFrames || stack.Len()+len(entry)+len(marker) > maxBytes {
			stack.WriteString(marker)
			break
		}
		stack.WriteString(entry)
		if !more {
			break
		}
	}
	return stack.String()
}

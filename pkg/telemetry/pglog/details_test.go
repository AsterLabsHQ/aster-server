package pglog

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

func TestErrorLogAttrsPostgres(t *testing.T) {
	err := fmt.Errorf("hidden-wrapper: %w", &pgconn.PgError{
		Code: "23505", SeverityUnlocalized: "ERROR", Severity: "hidden-localized",
		SchemaName: "public", TableName: "users", ColumnName: "email", ConstraintName: "users_email_key", Routine: "_bt_check_unique",
		Message: "hidden-message", Detail: "hidden-detail", Hint: "hidden-hint", Where: "hidden-where", InternalQuery: "hidden-query",
	})
	got := diagnosticFields(t, telemetry.ErrorLogAttrs(err, Details))
	want := map[string]string{
		"error_type": "*fmt.wrapError", "error_chain": "*fmt.wrapError -> *pgconn.PgError",
		"sqlstate": "23505", "pg_severity": "ERROR", "pg_schema": "public", "pg_table": "users",
		"pg_column": "email", "pg_constraint": "users_email_key", "pg_routine": "_bt_check_unique",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("unexpected postgres diagnostics: %v", got)
	}
}

func TestErrorLogAttrsJoinedBranches(t *testing.T) {
	first := &pgconn.PgError{Code: "23505"}
	err := errors.Join(first, errors.New("hidden-other"), &pgconn.PgError{Code: "40001"})
	got := diagnosticFields(t, telemetry.ErrorLogAttrs(err, Details))
	if got["sqlstate"] != "23505" || len(got) != 3 {
		t.Fatalf("the first PgError was not kept: %v", got)
	}
	first.Code = ""
	if got := diagnosticFields(t, telemetry.ErrorLogAttrs(err, Details)); len(got) != 2 {
		t.Fatalf("expected no identifiers for the first PgError: %v", got)
	}
}

type customIsAsError struct{ pg *pgconn.PgError }

func (customIsAsError) Error() string { return "hidden-custom" }

func (customIsAsError) Is(target error) bool { return target == context.Canceled }

func (e customIsAsError) As(target any) bool {
	pg, ok := target.(**pgconn.PgError)
	if ok {
		*pg = e.pg
	}
	return ok
}

func TestDetailsSkipNilPgError(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"typed nil", (*pgconn.PgError)(nil)},
		{"As returns nil", customIsAsError{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := errors.Join(tc.err, &pgconn.PgError{Code: "23505"})
			got := diagnosticFields(t, telemetry.ErrorLogAttrs(err, Details))
			if got["sqlstate"] != "23505" {
				t.Fatalf("nil PgError obscured sibling diagnostics: %v", got)
			}
		})
	}
}

func TestDetailsBoundedWalk(t *testing.T) {
	var err error = customIsAsError{pg: &pgconn.PgError{Code: "40001"}}
	for range 31 {
		err = fmt.Errorf("hidden: %w", err)
	}
	got := diagnosticFields(t, telemetry.ErrorLogAttrs(err, Details))
	if got["error_class"] != "cancelled" || got["sqlstate"] != "40001" {
		t.Fatalf("custom Is and As at node 32 were not honored: %v", got)
	}
	if got := diagnosticFields(t, telemetry.ErrorLogAttrs(fmt.Errorf("outer: %w", err), Details)); got["sqlstate"] != "" {
		t.Fatalf("node 33 was inspected: %v", got)
	}

	cycle := &url.Error{}
	cycle.Err = cycle
	done := make(chan []slog.Attr, 1)
	go func() { done <- telemetry.ErrorLogAttrs(errors.Join(context.DeadlineExceeded, cycle), Details) }()
	select {
	case attrs := <-done:
		if got := diagnosticFields(t, attrs); got["error_class"] != "timeout" || len(got) != 3 {
			t.Fatalf("joined cycle after an early match: %v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("error inspection did not return")
	}
}

func diagnosticFields(t *testing.T, attrs []slog.Attr) map[string]string {
	t.Helper()
	fields := make(map[string]string, len(attrs))
	for _, attr := range attrs {
		if _, exists := fields[attr.Key]; exists || strings.Contains(attr.String(), "hidden-") {
			t.Fatalf("duplicate or sensitive diagnostic field %q", attr.Key)
		}
		fields[attr.Key] = attr.Value.String()
	}
	return fields
}

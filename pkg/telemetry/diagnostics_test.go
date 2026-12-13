package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestErrorLogAttrs(t *testing.T) {
	if attrs := ErrorLogAttrs(nil); attrs != nil {
		t.Fatalf("unexpected attributes for nil: %v", attrs)
	}
	leaf := errors.New("hidden-cause")
	wrapped := fmt.Errorf("hidden-inner: %w", leaf)
	for _, tc := range []struct {
		name                string
		err                 error
		outer, chain, class string
	}{
		{"plain", leaf, "*errors.errorString", "*errors.errorString", ""},
		{"wrapped", fmt.Errorf("hidden-outer: %w", wrapped), "*fmt.wrapError",
			"*fmt.wrapError -> *fmt.wrapError -> *errors.errorString", ""},
		{"joined", errors.Join(wrapped, context.DeadlineExceeded), "*errors.joinError",
			"*errors.joinError -> *fmt.wrapError -> *errors.errorString -> context.deadlineExceededError", "timeout"},
		{"cancelled", fmt.Errorf("hidden: %w", context.Canceled), "*fmt.wrapError",
			"*fmt.wrapError -> *errors.errorString", "cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := diagnosticFields(t, ErrorLogAttrs(tc.err))
			want := map[string]string{"error_type": tc.outer, "error_chain": tc.chain}
			if tc.class != "" {
				want["error_class"] = tc.class
			}
			if !maps.Equal(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}
}

func TestErrorLogAttrsChainLimit(t *testing.T) {
	var err error = &pgconn.PgError{Code: "23505"}
	for range 7 {
		err = fmt.Errorf("wrapped: %w", err)
	}
	got := diagnosticFields(t, ErrorLogAttrs(err))
	if got["error_chain"] != strings.Repeat("*fmt.wrapError -> ", 7)+"*pgconn.PgError" || len(got) != 3 {
		t.Fatalf("unexpected diagnostics at the limit: %v", got)
	}
	got = diagnosticFields(t, ErrorLogAttrs(fmt.Errorf("outer: %w", err)))
	if got["error_chain"] != strings.Repeat("*fmt.wrapError -> ", 8)+"[truncated]" || got["sqlstate"] != "23505" {
		t.Fatalf("chain truncation lost diagnostics: %v", got)
	}
	// The walk budget covers 32 nodes: a PgError at node 32 is found, at 33 it is not.
	err = &pgconn.PgError{Code: "23505"}
	for range 31 {
		err = fmt.Errorf("wrapped: %w", err)
	}
	if got = diagnosticFields(t, ErrorLogAttrs(err)); got["sqlstate"] != "23505" {
		t.Fatalf("node 32 was not inspected: %v", got)
	}
	if got = diagnosticFields(t, ErrorLogAttrs(fmt.Errorf("outer: %w", err))); got["sqlstate"] != "" {
		t.Fatalf("node 33 was inspected: %v", got)
	}
}

func TestErrorLogAttrsJoinedBranches(t *testing.T) {
	got := diagnosticFields(t, ErrorLogAttrs(errors.Join(
		&pgconn.PgError{Code: "23505"}, errors.New("hidden-other"), &pgconn.PgError{Code: "40001"})))
	if got["sqlstate"] != "23505" {
		t.Fatalf("the first PgError was not kept: %v", got)
	}
	got = diagnosticFields(t, ErrorLogAttrs(errors.Join(context.Canceled, context.DeadlineExceeded)))
	if got["error_class"] != "timeout" {
		t.Fatalf("timeout should win over cancellation: %v", got)
	}
}

func TestErrorLogAttrsPostgres(t *testing.T) {
	err := fmt.Errorf("hidden-wrapper: %w", &pgconn.PgError{
		Code: "23505", SeverityUnlocalized: "ERROR", Severity: "hidden-localized",
		SchemaName: "public", TableName: "users", ColumnName: "email", ConstraintName: "users_email_key", Routine: "_bt_check_unique",
		Message: "hidden-message", Detail: "hidden-detail", Hint: "hidden-hint", Where: "hidden-where", InternalQuery: "hidden-query",
	})
	got := diagnosticFields(t, ErrorLogAttrs(err))
	want := map[string]string{
		"error_type": "*fmt.wrapError", "error_chain": "*fmt.wrapError -> *pgconn.PgError",
		"sqlstate": "23505", "pg_severity": "ERROR", "pg_schema": "public", "pg_table": "users",
		"pg_column": "email", "pg_constraint": "users_email_key", "pg_routine": "_bt_check_unique",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("unexpected postgres diagnostics: %v", got)
	}
}

func TestPanicLogAttrs(t *testing.T) {
	got := diagnosticFields(t, PanicLogAttrs("hidden-panic"))
	if got["panic_type"] != "string" || len(got) != 2 ||
		!strings.HasPrefix(got["stack"], "github.com/AsterLabsHQ/aster-server/pkg/telemetry.TestPanicLogAttrs\n") {
		t.Fatalf("the stack should start at the caller of PanicLogAttrs: %v", got)
	}
	got = diagnosticFields(t, PanicLogAttrs(fmt.Errorf("hidden-panic: %w", context.Canceled)))
	if got["panic_type"] != "*fmt.wrapError" || got["error_chain"] != "*fmt.wrapError -> *errors.errorString" ||
		got["error_class"] != "cancelled" || got["stack"] == "" || len(got) != 4 {
		t.Fatalf("unexpected error panic diagnostics: %v", got)
	}
}

type cyclicError struct{}

func (e *cyclicError) Error() string { return "hidden-cycle" }

func (e *cyclicError) Unwrap() error { return e }

// customIsAsError matches context.Canceled and yields a PgError only through its
// own Is and As methods, which a bounded walk must still honor.
type customIsAsError struct{}

func (customIsAsError) Error() string { return "hidden-custom" }

func (customIsAsError) Is(target error) bool { return target == context.Canceled }

func (customIsAsError) As(target any) bool {
	pg, ok := target.(**pgconn.PgError)
	if ok {
		*pg = &pgconn.PgError{Code: "40001"}
	}
	return ok
}

func boundedFields(t *testing.T, err error) map[string]string {
	t.Helper()
	done := make(chan []slog.Attr, 1)
	go func() { done <- ErrorLogAttrs(err) }()
	select {
	case attrs := <-done:
		return diagnosticFields(t, attrs)
	case <-time.After(5 * time.Second):
		t.Fatal("error inspection did not return")
		return nil
	}
}

func TestErrorLogAttrsBoundsCyclicErrors(t *testing.T) {
	cycle := &cyclicError{}
	got := boundedFields(t, cycle)
	if got["error_chain"] != strings.Repeat("*telemetry.cyclicError -> ", 8)+"[truncated]" || len(got) != 2 {
		t.Fatalf("self-referential error: %v", got)
	}
	got = boundedFields(t, errors.Join(context.DeadlineExceeded, cycle))
	if got["error_class"] != "timeout" || got["sqlstate"] != "" {
		t.Fatalf("joined cycle after an early match: %v", got)
	}
	got = boundedFields(t, fmt.Errorf("hidden: %w", customIsAsError{}))
	if got["error_class"] != "cancelled" || got["sqlstate"] != "40001" {
		t.Fatalf("custom Is and As methods were not honored: %v", got)
	}
}

const panicArgumentSentinel uint64 = 0x5eed1234abcd

//go:noinline
func spillPanicArgument() {}

// The call before the panic spills code to the stack, where debug.Stack would
// print it as an argument word.
//
//go:noinline
func panicWithArgument(code uint64) {
	spillPanicArgument()
	panic(fmt.Sprint(code > 0))
}

func TestPanicStackOmitsArgumentValues(t *testing.T) {
	var got map[string]string
	func() {
		defer func() { got = diagnosticFields(t, PanicLogAttrs(recover())) }()
		panicWithArgument(panicArgumentSentinel)
	}()
	if !strings.Contains(got["stack"], "panicWithArgument") || !strings.Contains(got["stack"], "diagnostics_test.go:") ||
		strings.Contains(strings.ToLower(got["stack"]), fmt.Sprintf("%x", panicArgumentSentinel)) {
		t.Fatalf("stack must name the panicking frame without argument words:\n%s", got["stack"])
	}
}

func TestPanicStackLimits(t *testing.T) {
	pcs := make([]uintptr, 16)
	pcs = pcs[:runtime.Callers(0, pcs)]
	if stack := formatStack(pcs, 1, 1<<20); strings.Count(stack, "\n\t") != 1 || !strings.HasSuffix(stack, "[truncated]\n") {
		t.Fatalf("frame limit was not applied:\n%s", stack)
	}
	const marker = "[truncated]\n"
	frame := strings.TrimSuffix(formatStack(pcs, 1, 1<<20), marker)
	for _, trial := range []struct {
		pcs      []uintptr
		maxBytes int
		want     string
	}{
		{pcs[:1], len(frame), frame},
		{pcs, len(frame) + len(marker), frame + marker},
		{pcs, len(frame) + len(marker) - 1, marker},
		{pcs, len(marker) - 1, ""},
	} {
		if stack := formatStack(trial.pcs, len(pcs)+8, trial.maxBytes); stack != trial.want {
			t.Fatalf("byte limit %d: got %q, want %q", trial.maxBytes, stack, trial.want)
		}
	}
	if formatStack(nil, 1, 1) != "" {
		t.Fatal("an empty stack should stay empty")
	}
	stack := diagnosticFields(t, deepPanicAttrs(panicStackFrames+8))["stack"]
	if strings.Count(stack, "\n\t") != panicStackFrames || !strings.HasSuffix(stack, marker) {
		t.Fatalf("a deep panic stack kept %d frames", strings.Count(stack, "\n\t"))
	}
}

//go:noinline
func deepPanicAttrs(depth int) []slog.Attr {
	if depth == 0 {
		return PanicLogAttrs("hidden-deep")
	}
	return deepPanicAttrs(depth - 1)
}

func TestDiagnosticsSurviveFaultyErrors(t *testing.T) {
	var nilURL *url.Error
	got := diagnosticFields(t, ErrorLogAttrs(nilURL))
	if want := map[string]string{"error_type": "*url.Error", "error_chain": "[uninspectable]"}; !maps.Equal(got, want) {
		t.Fatalf("typed nil error: got %v, want %v", got, want)
	}
	got = diagnosticFields(t, PanicLogAttrs(nilURL))
	if got["panic_type"] != "*url.Error" || got["error_chain"] != "[uninspectable]" || got["stack"] == "" || len(got) != 3 {
		t.Fatalf("typed nil panic value: %v", got)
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

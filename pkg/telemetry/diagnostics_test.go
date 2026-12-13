package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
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
	err := context.DeadlineExceeded
	for range 7 {
		err = fmt.Errorf("wrapped: %w", err)
	}
	got := diagnosticFields(t, ErrorLogAttrs(err))
	if got["error_chain"] != strings.Repeat("*fmt.wrapError -> ", 7)+"context.deadlineExceededError" || len(got) != 3 {
		t.Fatalf("unexpected diagnostics at the limit: %v", got)
	}
	got = diagnosticFields(t, ErrorLogAttrs(fmt.Errorf("outer: %w", err)))
	if got["error_chain"] != strings.Repeat("*fmt.wrapError -> ", 8)+"[truncated]" || got["error_class"] != "timeout" {
		t.Fatalf("chain truncation lost diagnostics: %v", got)
	}
	// Add 24 wrappers to put the timeout exactly at node 32.
	for range 24 {
		err = fmt.Errorf("wrapped: %w", err)
	}
	if got = diagnosticFields(t, ErrorLogAttrs(err)); got["error_class"] != "timeout" {
		t.Fatalf("node 32 was not inspected: %v", got)
	}
	if got = diagnosticFields(t, ErrorLogAttrs(fmt.Errorf("outer: %w", err))); got["error_class"] != "" {
		t.Fatalf("node 33 was inspected: %v", got)
	}
}

func TestErrorLogAttrsJoinedBranches(t *testing.T) {
	got := diagnosticFields(t, ErrorLogAttrs(errors.Join(context.Canceled, context.DeadlineExceeded)))
	if got["error_class"] != "timeout" {
		t.Fatalf("timeout should win over cancellation: %v", got)
	}
}

func TestErrorLogAttrsDetails(t *testing.T) {
	first := func(err error) []slog.Attr {
		if err == context.Canceled {
			return []slog.Attr{slog.String("source", "first")}
		}
		return nil
	}
	second := func(error) []slog.Attr {
		return []slog.Attr{slog.String("source", "second")}
	}
	got := diagnosticFields(t, ErrorLogAttrs(context.Canceled, first, second))
	if got["source"] != "first" {
		t.Fatalf("expected first match: %v", got)
	}
	got = diagnosticFields(t, ErrorLogAttrs(errors.Join(context.Canceled, context.DeadlineExceeded), first, second))
	if got["source"] != "second" || got["error_class"] != "timeout" {
		t.Fatalf("expected outer match and a complete walk: %v", got)
	}
}

func TestErrorLogAttrsSkipsNilDetail(t *testing.T) {
	okDetail := func(error) []slog.Attr {
		return []slog.Attr{slog.String("source", "ok")}
	}
	got := diagnosticFields(t, ErrorLogAttrs(context.Canceled, nil, okDetail))
	if got["error_class"] != "cancelled" || got["source"] != "ok" || got["error_chain"] != "*errors.errorString" {
		t.Fatalf("nil detail lost diagnostics: %v", got)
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
	if got["error_class"] != "timeout" {
		t.Fatalf("joined cycle after an early match: %v", got)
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
}

func TestPanicStackFrameLimit(t *testing.T) {
	// Long source paths may exhaust the production byte budget before frame 64.
	stack := deepPanicStack(72, math.MaxInt)
	if strings.Count(stack, "\n\t") != 64 || !strings.HasSuffix(stack, "[truncated]\n") {
		t.Fatalf("a deep panic stack kept %d frames", strings.Count(stack, "\n\t"))
	}
}

func TestPanicStackByteLimit(t *testing.T) {
	// Repeat a real frame until the byte limit alone forces truncation.
	const marker = "[truncated]\n"
	pcs := make([]uintptr, 1)
	runtime.Callers(1, pcs)
	frame := formatStack(pcs, 1, math.MaxInt)
	count := (16<<10 - len(marker)) / len(frame)
	stack := formatStack(slices.Repeat(pcs, count+2), math.MaxInt, panicStackBytes)
	if stack != strings.Repeat(frame, count)+marker {
		t.Fatalf("unexpected truncation at %d bytes", len(stack))
	}
	if stack := deepPanicStack(72, len(marker)); stack != marker {
		t.Fatalf("capture ignored the byte limit: %q", stack)
	}
}

//go:noinline
func deepPanicStack(depth, maxBytes int) string {
	if depth == 0 {
		return panicStack(maxBytes)
	}
	return deepPanicStack(depth-1, maxBytes)
}

func TestDiagnosticsSurviveFaultyErrors(t *testing.T) {
	broken := func(error) []slog.Attr { panic("hidden-detail") }
	got := diagnosticFields(t, ErrorLogAttrs(context.Canceled, broken))
	if got["error_chain"] != "[uninspectable]" || len(got) != 2 {
		t.Fatalf("unexpected diagnostics after detail panic: %v", got)
	}
	var nilURL *url.Error
	got = diagnosticFields(t, ErrorLogAttrs(nilURL))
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

func TestPanicLogAttrsStackByteLimit(t *testing.T) {
	stack := diagnosticFields(t, deepPanicLogAttrs(56))["stack"]
	if len(stack) > 16<<10 || !strings.Contains(stack, "deepPanicLogAttrs") || !strings.HasSuffix(stack, "[truncated]\n") {
		t.Fatalf("expected a truncated stack within 16 KiB, got %d bytes", len(stack))
	}
}

// Give each recursive frame a virtual filename over 300 bytes long so that
// 56 frames exceed 16 KiB before the 64-frame limit, even with -trimpath.
func deepPanicLogAttrs(depth int) []slog.Attr {
	if depth == 0 {
		return PanicLogAttrs("hidden-panic")
	}
//line 深栈测试目录/深栈测试目录/深栈测试目录/深栈测试目录/深栈测试目录/深栈测试目录/深栈测试目录/深栈测试目录/深栈测试目录/深栈测试目录/深栈测试目录/深栈测试目录/深栈测试目录/深栈测试目录/深栈测试目录/深栈测试目录/diagnostics_test.go:1
	return deepPanicLogAttrs(depth - 1)
}

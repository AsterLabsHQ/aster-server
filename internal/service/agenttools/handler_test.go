package agenttools

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestToolErrorsHideInternalFailures(t *testing.T) {
	var logged error
	h := NewHandler(nil, nil, nil, nil, nil, func(_ context.Context, _, requestID string, err error) {
		if requestID != "request" {
			t.Errorf("request ID %q", requestID)
		}
		logged = err
	})
	if got := h.publicError(t.Context(), "request", errs.Invalid("unknown_field", "字段不存在")).Error(); got != "unknown_field: 字段不存在" || logged != nil {
		t.Fatalf("refusal %q, logged %v", got, logged)
	}
	failure := errors.New("password=secret")
	if got := h.publicError(t.Context(), "request", failure).Error(); strings.Contains(got, "secret") || !errors.Is(logged, failure) {
		t.Fatalf("failure %q, logged %v", got, logged)
	}
}

func TestToolInputsAcceptAnyFieldValue(t *testing.T) {
	schema, err := inputSchema[patchInput]().Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []any{"text", 7.0, true, nil, []any{"a"}, map[string]any{"start": "2026-12-24"}} {
		if err := schema.Validate(map[string]any{"revision": "r", "values": map[string]any{"field": value}}); err != nil {
			t.Errorf("%v: %v", value, err)
		}
	}
	if schema.Validate(map[string]any{"values": map[string]any{}}) == nil {
		t.Error("a change without a revision was accepted")
	}
}

package id

import (
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestUUIDv7GenerationAndValidation(t *testing.T) {
	gen := Default()
	raw, err := gen.NewUUIDv7()
	if err != nil {
		t.Fatalf("NewUUIDv7 failed: %v", err)
	}
	if raw.Version() != 7 || raw.Variant() != uuid.RFC4122 {
		t.Fatalf("unexpected UUID version/variant: v=%d var=%v", raw.Version(), raw.Variant())
	}
	if !IsValidUUIDv7(raw.String()) {
		t.Fatalf("generated UUIDv7 rejected by IsValidUUIDv7: %q", raw.String())
	}

	str, err := gen.NewString()
	if err != nil {
		t.Fatalf("NewString failed: %v", err)
	}
	parsed, err := ParseUUIDv7(str)
	if err != nil || parsed.String() != str {
		t.Fatalf("ParseUUIDv7(%q) = (%v, %v)", str, parsed, err)
	}
	if str == raw.String() {
		t.Fatalf("consecutive UUIDv7 calls collided: %q", str)
	}

	invalidCases := []struct {
		name  string
		value string
	}{
		{"empty", ""},
		{"legacy string", "work-item-1"},
		{"uppercase UUIDv7", strings.ToUpper(str)},
		{"braced UUIDv7", "{" + str + "}"},
		{"UUIDv4", uuid.NewString()},
		{"wrong variant", "01961409-0ed9-720a-702a-100000000001"},
		{"no dashes", strings.ReplaceAll(str, "-", "")},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if IsValidUUIDv7(tc.value) {
				t.Fatalf("IsValidUUIDv7 unexpectedly accepted %q", tc.value)
			}
			if _, err := ParseUUIDv7(tc.value); !errors.Is(err, ErrInvalidUUIDv7) {
				t.Fatalf("ParseUUIDv7(%q) err = %v, want ErrInvalidUUIDv7", tc.value, err)
			}
		})
	}
}

func TestNewRequestID(t *testing.T) {
	hex32 := regexp.MustCompile(`^[0-9a-f]{32}$`)
	first, err := NewRequestID()
	if err != nil {
		t.Fatalf("NewRequestID failed: %v", err)
	}
	second, err := NewRequestID()
	if err != nil {
		t.Fatalf("second NewRequestID failed: %v", err)
	}
	if !hex32.MatchString(first) || !hex32.MatchString(second) {
		t.Fatalf("request IDs did not match 32 lowercase hex format: %q, %q", first, second)
	}
	if first == second {
		t.Fatalf("consecutive request IDs collided: %q", first)
	}
}

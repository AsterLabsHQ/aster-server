package model

import (
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestValidateIdempotencyKey(t *testing.T) {
	if err := ValidateIdempotencyKey(strings.Repeat("a", 128)); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"", "bad key", strings.Repeat("a", 129)} {
		if err := ValidateIdempotencyKey(key); !errs.HasCode(err, "invalid_idempotency_key") {
			t.Fatalf("invalid key %q returned %v", key, err)
		}
	}
}

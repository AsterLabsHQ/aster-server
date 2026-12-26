package model

import (
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestValidatePositiveRevision(t *testing.T) {
	for _, rev := range []int64{-1, 0} {
		if err := ValidatePositiveRevision(rev); !errs.HasCode(err, "invalid_revision") {
			t.Fatalf("revision %d: %v", rev, err)
		}
	}
	if err := ValidatePositiveRevision(1); err != nil {
		t.Fatal(err)
	}
}

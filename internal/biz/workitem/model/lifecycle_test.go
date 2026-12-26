package model

import (
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestRequireRecordMutable(t *testing.T) {
	for _, tc := range []struct {
		terminated, frozen bool
		code               string
	}{
		{false, false, ""},
		{true, false, "record_terminated"},
		{false, true, "record_frozen"},
		{true, true, "record_terminated"},
	} {
		err := RequireRecordMutable(tc.terminated, tc.frozen)
		if tc.code == "" {
			if err != nil {
				t.Fatalf("active item rejected: %v", err)
			}
			continue
		}
		if domain, ok := errs.As(err); !ok || domain.Status != 409 || domain.Code != tc.code {
			t.Errorf("terminated=%t frozen=%t: got %v, want conflict %s", tc.terminated, tc.frozen, err, tc.code)
		}
	}
}

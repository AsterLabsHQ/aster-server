package files

import (
	"math"
	"testing"
	"time"
)

func TestVerifyBudget(t *testing.T) {
	for _, tc := range []struct {
		size, rate int64
		seconds    int64
	}{{1, math.MaxInt64, 31}, {4, 2, 32}, {5, 2, 33}, {50 << 30, 10 << 20, 5150}, {10000 << 30, 1, 604800}} {
		if got := verifyBudget(tc.size, tc.rate); got != time.Duration(tc.seconds)*time.Second {
			t.Errorf("verifyBudget(%d,%d)=%v, want %ds", tc.size, tc.rate, got, tc.seconds)
		}
	}
}

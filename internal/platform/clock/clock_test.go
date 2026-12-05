package clock

import (
	"sync"
	"testing"
	"time"
)

func TestSystemClockReturnsUTC(t *testing.T) {
	before := time.Now().UTC().Add(-time.Second)
	got := System().Now()
	after := time.Now().UTC().Add(time.Second)
	if got.Location() != time.UTC {
		t.Fatalf("expected UTC location, got %v", got.Location())
	}
	if got.Before(before) || got.After(after) {
		t.Fatalf("system clock %v outside [%v, %v]", got, before, after)
	}
}

func TestDefaultClockFallback(t *testing.T) {
	if _, ok := Default(nil).(SystemClock); !ok {
		t.Fatalf("Default(nil) did not return SystemClock")
	}
	fixed := NewFixed(time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC))
	if Default(fixed) != fixed {
		t.Fatalf("Default(fixed) did not preserve explicit clock")
	}
}

func TestFixedClockSetAdvanceAndConcurrency(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	start := time.Date(2026, 12, 5, 20, 0, 0, 0, loc)
	fixed := NewFixed(start)
	if got := fixed.Now(); !got.Equal(start) || got.Location() != time.UTC {
		t.Fatalf("NewFixed normalized unexpectedly: %v", got)
	}

	next := fixed.Advance(5 * time.Minute)
	if !next.Equal(start.Add(5*time.Minute)) || !fixed.Now().Equal(next) {
		t.Fatalf("Advance = %v, Now = %v", next, fixed.Now())
	}

	reset := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	fixed.Set(reset)
	if !fixed.Now().Equal(reset) {
		t.Fatalf("Set did not update clock: %v", fixed.Now())
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				_ = fixed.Advance(time.Millisecond)
				_ = fixed.Now()
			}
		})
	}
	wg.Wait()
	want := reset.Add(400 * time.Millisecond)
	if got := fixed.Now(); !got.Equal(want) {
		t.Fatalf("concurrent Advance ended at %v, want %v", got, want)
	}
}

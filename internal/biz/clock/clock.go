// Package clock provides an injectable time source for deterministic testing
// and consistent UTC timestamps across backend layers.
package clock

import (
	"sync"
	"time"
)

// Clock supplies the current instant.
type Clock interface {
	Now() time.Time
}

// SystemClock reads the host wall clock in UTC.
type SystemClock struct{}

// Now returns the current UTC time.
func (SystemClock) Now() time.Time {
	return time.Now().UTC()
}

// System returns the default host-backed UTC clock.
func System() Clock {
	return SystemClock{}
}

// Default returns c when non-nil, or System otherwise.
func Default(c Clock) Clock {
	if c == nil {
		return System()
	}
	return c
}

// Fixed is a concurrency-safe deterministic clock for tests.
type Fixed struct {
	mu      sync.RWMutex
	current time.Time
}

// NewFixed constructs a deterministic clock starting at instant in UTC.
func NewFixed(instant time.Time) *Fixed {
	return &Fixed{current: instant.UTC()}
}

// Now returns the currently pinned UTC instant.
func (f *Fixed) Now() time.Time {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.current
}

// Set moves the clock to instant in UTC.
func (f *Fixed) Set(instant time.Time) {
	f.mu.Lock()
	f.current = instant.UTC()
	f.mu.Unlock()
}

// Advance moves the clock forward by delta and returns the resulting instant.
func (f *Fixed) Advance(delta time.Duration) time.Time {
	f.mu.Lock()
	f.current = f.current.Add(delta)
	next := f.current
	f.mu.Unlock()
	return next
}

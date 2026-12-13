// Package logtest isolates changes to the process logger in serial tests.
package logtest

import (
	"log"
	"log/slog"
	"testing"
)

// PreserveDefault restores both loggers, including the bridge installed by slog.SetDefault.
func PreserveDefault(t testing.TB) {
	t.Helper()
	previous := slog.Default()
	writer, flags := log.Writer(), log.Flags()
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetOutput(writer)
		log.SetFlags(flags)
	})
}

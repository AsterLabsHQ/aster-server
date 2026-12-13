package bench

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestRunBenchSeedRejectsNonBenchDatabase(t *testing.T) {
	var out bytes.Buffer
	err := runBenchSeed(context.Background(), "postgres://ones:ones_local@127.0.0.1:55432/ones_test?sslmode=disable", []string{"--scale=S", "--seed=1"}, &out)
	if err == nil {
		t.Fatal("expected runBenchSeed to reject ones_test")
	}
	if !strings.Contains(err.Error(), "ones_bench") {
		t.Fatalf("expected error mentioning ones_bench, got: %v", err)
	}
}

func TestRunBenchFastRejectsNonBenchDatabase(t *testing.T) {
	var out bytes.Buffer
	err := runBenchFast(context.Background(), "postgres://ones:ones_local@127.0.0.1:55432/ones_test?sslmode=disable", []string{"--seed=42"}, &out)
	if err == nil {
		t.Fatal("expected runBenchFast to reject ones_test")
	}
	if !strings.Contains(err.Error(), "ones_bench") {
		t.Fatalf("expected error mentioning ones_bench, got: %v", err)
	}
}

func TestBenchTenantFlagsRespectGuardAndSQ6Scope(t *testing.T) {
	const dsn = "postgres://localhost/ones_test?sslmode=disable"
	var out bytes.Buffer
	args := []string{"--tenant=bench-m10-s42-t02"}
	for name, err := range map[string]error{
		"seed":  runBenchSeed(t.Context(), dsn, []string{"--scale=M10"}, &out),
		"run":   runBenchRun(t.Context(), dsn, args, &out),
		"write": runBenchWrite(t.Context(), dsn, args, &out),
	} {
		if err == nil || !strings.Contains(err.Error(), "ones_bench") {
			t.Fatalf("%s did not parse the benchmark flags and reject the wrong database: %v", name, err)
		}
	}
	if err := runBenchWrite(t.Context(), dsn, append(args, "--sq6-signoff"), &out); err == nil || !strings.Contains(err.Error(), "--sq6-signoff") {
		t.Fatalf("expected SQ6 to reject explicit tenant selection: %v", err)
	}
}

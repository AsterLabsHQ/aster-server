package main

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

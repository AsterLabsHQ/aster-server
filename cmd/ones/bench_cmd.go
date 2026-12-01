package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"ones.local/backend/internal/bench"
)

func runBenchSeed(ctx context.Context, dsn string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("bench-seed", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	scaleFlag := fs.String("scale", "M", "benchmark data scale: S, M, or L")
	seedFlag := fs.Int64("seed", 1, "deterministic PRNG seed")
	noVerify := fs.Bool("no-verify", false, "skip post-seed business API spot-checks")
	verifyOnly := fs.Bool("verify-only", false, "only run post-seed business API verification against ones_bench")
	if err := fs.Parse(args); err != nil {
		return operatorInputError("usage: ones bench-seed [--scale=S|M|L] [--seed=N]")
	}
	if fs.NArg() != 0 {
		return operatorInputError("usage: ones bench-seed [--scale=S|M|L] [--seed=N]")
	}
	if err := bench.ValidateDSN(dsn); err != nil {
		return operatorInputError(err.Error())
	}
	if *verifyOnly {
		if err := bench.VerifyDSN(ctx, dsn); err != nil {
			fmt.Fprintf(os.Stderr, "bench-seed verify error: %v\n", err)
			return err
		}
		fmt.Fprintln(out, `{"verificationPassed": true}`)
		return nil
	}
	scale, err := bench.ParseScale(*scaleFlag)
	if err != nil {
		return operatorInputError(err.Error())
	}
	report, err := bench.Seed(ctx, dsn, bench.SeedOptions{
		Scale:  scale,
		Seed:   *seedFlag,
		Reset:  true,
		Verify: !*noVerify,
	})
	if err != nil {
		if errors.Is(err, bench.ErrWrongDatabase) {
			return operatorInputError(err.Error())
		}
		fmt.Fprintf(os.Stderr, "bench-seed error: %v\n", err)
		return err
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		return fmt.Errorf("encode bench-seed report: %w", err)
	}
	return nil
}

func runBenchCommand(ctx context.Context, command string, dsn string, args []string) error {
	switch command {
	case "bench-seed":
		return runBenchSeed(ctx, dsn, args, os.Stdout)
	default:
		return operatorInputError("unknown benchmark command")
	}
}

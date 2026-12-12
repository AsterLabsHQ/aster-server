package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ones.local/backend/internal/tools/bench"
)

func runBenchSeed(ctx context.Context, dsn string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("bench-seed", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	scaleFlag := fs.String("scale", "M", "benchmark data scale: S, M, M10, L, or SQ6")
	seedFlag := fs.Int64("seed", 1, "deterministic PRNG seed")
	noVerify := fs.Bool("no-verify", false, "skip post-seed business API spot-checks")
	verifyOnly := fs.Bool("verify-only", false, "only run post-seed business API verification against ones_bench")
	if err := fs.Parse(args); err != nil {
		return operatorInputError("usage: ones bench-seed [--scale=S|M|M10|L|SQ6] [--seed=N]")
	}
	if fs.NArg() != 0 {
		return operatorInputError("usage: ones bench-seed [--scale=S|M|M10|L|SQ6] [--seed=N]")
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

func runBenchRun(ctx context.Context, dsn string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("bench-run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	tenant := fs.String("tenant", "", "organization slug, required with multiple tenants")
	scenariosFlag := fs.String("scenarios", "all", "comma-separated scenarios, 'all', or 'fast'")
	durationFlag := fs.Duration("duration", 5*time.Second, "duration per (scenario, identity)")
	minItersFlag := fs.Int("min-iters", 3, "minimum iterations per (scenario, identity)")
	maxItersFlag := fs.Int("max-iters", 300, "maximum iterations per (scenario, identity)")
	includeHTTP := fs.Bool("http", true, "include HTTP control scenarios")
	explainSlow := fs.Bool("explain-slow", true, "capture EXPLAIN (ANALYZE, BUFFERS) for scenarios exceeding p95 target")
	outDirFlag := fs.String("out-dir", "", "directory for <date>-<scale>-<tenant>.{md,json} report files")
	outputFlag := fs.String("output", "", "explicit output path prefix for .{md,json} report files")
	compareFlag := fs.String("compare", "", "optional path to a previous ReadBenchReport .json file for p95 comparison")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return operatorInputError("usage: ones bench-run [--tenant=SLUG] [--scenarios=all|fast|a,b] [--duration=5s] [--http=true] [--out-dir=DIR] [--output=PREFIX] [--compare=PREV.json]")
	}
	if err := bench.ValidateDSN(dsn); err != nil {
		return operatorInputError(err.Error())
	}
	report, err := bench.RunReadBench(ctx, dsn, bench.ReadBenchOptions{
		TenantSlug:  *tenant,
		Scenarios:   bench.ParseScenarioList(*scenariosFlag),
		Duration:    *durationFlag,
		MinIters:    *minItersFlag,
		MaxIters:    *maxItersFlag,
		IncludeHTTP: *includeHTTP,
		ExplainSlow: *explainSlow,
	})
	if err != nil {
		if errors.Is(err, bench.ErrWrongDatabase) {
			return operatorInputError(err.Error())
		}
		fmt.Fprintf(os.Stderr, "bench-run error: %v\n", err)
		return err
	}
	if err := attachReadBenchComparison(&report, *compareFlag); err != nil {
		return err
	}

	var mdPath, jsonPath string
	basePath := strings.TrimSpace(*outputFlag)
	if basePath == "" && strings.TrimSpace(*outDirFlag) != "" {
		scaleName := strings.ToUpper(report.Scale)
		if scaleName == "" {
			scaleName = "M"
		}
		basePath = filepath.Join(*outDirFlag, fmt.Sprintf("%s-%s-%s", report.GeneratedAt.Format("2006-01-02"), scaleName, report.TenantSlug))
	}
	if basePath != "" {
		mdPath, jsonPath, err = bench.WriteReadBenchReport(basePath, report)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bench-run write report error: %v\n", err)
			return err
		}
	}

	summary := struct {
		Scale            string                     `json:"scale"`
		TenantID         string                     `json:"tenantId"`
		TenantSlug       string                     `json:"tenantSlug"`
		OrganizationHost string                     `json:"organizationHost"`
		GitCommit        string                     `json:"gitCommit"`
		Scenarios        int                        `json:"scenarios"`
		DurationSec      float64                    `json:"durationSeconds"`
		Comparison       *bench.ReadBenchComparison `json:"comparison,omitempty"`
		MarkdownPath     string                     `json:"markdownPath,omitempty"`
		JSONPath         string                     `json:"jsonPath,omitempty"`
	}{
		Scale:            report.Scale,
		TenantID:         report.TenantID,
		TenantSlug:       report.TenantSlug,
		OrganizationHost: report.OrganizationHost,
		GitCommit:        report.GitCommit,
		Scenarios:        len(report.Scenarios),
		DurationSec:      report.DurationSeconds,
		Comparison:       report.Comparison,
		MarkdownPath:     mdPath,
		JSONPath:         jsonPath,
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(summary)
}

func attachReadBenchComparison(report *bench.ReadBenchReport, comparePath string) error {
	comparePath = strings.TrimSpace(comparePath)
	if comparePath == "" {
		return nil
	}
	baseline, err := bench.LoadReadBenchReport(comparePath)
	if err != nil {
		return operatorInputError(err.Error())
	}
	comp, err := bench.CompareReadBenchReports(baseline, *report, comparePath)
	if err != nil {
		return operatorInputError(err.Error())
	}
	report.Comparison = &comp
	return nil
}

func runBenchFast(ctx context.Context, dsn string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("bench-fast", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	seedFlag := fs.Int64("seed", 42, "deterministic PRNG seed for S-scale data")
	durationFlag := fs.Duration("duration", 2*time.Second, "duration per (scenario, identity)")
	minItersFlag := fs.Int("min-iters", 3, "minimum iterations per (scenario, identity)")
	maxItersFlag := fs.Int("max-iters", 200, "maximum iterations per (scenario, identity)")
	includeHTTP := fs.Bool("http", true, "include HTTP control scenarios")
	explainSlow := fs.Bool("explain-slow", true, "capture EXPLAIN (ANALYZE, BUFFERS) for scenarios exceeding p95 target")
	skipSeed := fs.Bool("skip-seed", false, "reuse existing S-scale data in ones_bench instead of re-seeding")
	outDirFlag := fs.String("out-dir", "", "directory for <date>-S-fast.{md,json} report files")
	outputFlag := fs.String("output", "", "explicit output path prefix for .{md,json} report files")
	compareFlag := fs.String("compare", "", "optional path to a previous ReadBenchReport .json file for p95 comparison")
	if err := fs.Parse(args); err != nil {
		return operatorInputError("usage: ones bench-fast [--seed=42] [--duration=2s] [--skip-seed=false] [--out-dir=DIR] [--output=PREFIX] [--compare=PREV.json]")
	}
	if fs.NArg() != 0 {
		return operatorInputError("usage: ones bench-fast [--seed=42] [--duration=2s] [--skip-seed=false] [--out-dir=DIR] [--output=PREFIX] [--compare=PREV.json]")
	}
	if err := bench.ValidateDSN(dsn); err != nil {
		return operatorInputError(err.Error())
	}

	started := time.Now()
	var seedSeconds float64
	if !*skipSeed {
		seedReport, err := bench.Seed(ctx, dsn, bench.SeedOptions{
			Scale:  bench.ScaleS,
			Seed:   *seedFlag,
			Reset:  true,
			Verify: true,
		})
		if err != nil {
			if errors.Is(err, bench.ErrWrongDatabase) {
				return operatorInputError(err.Error())
			}
			fmt.Fprintf(os.Stderr, "bench-fast seed error: %v\n", err)
			return err
		}
		seedSeconds = seedReport.DurationSeconds
	}

	report, err := bench.RunReadBench(ctx, dsn, bench.ReadBenchOptions{
		Scenarios:   append([]string(nil), bench.DefaultFastScenarios...),
		Duration:    *durationFlag,
		MinIters:    *minItersFlag,
		MaxIters:    *maxItersFlag,
		IncludeHTTP: *includeHTTP,
		ExplainSlow: *explainSlow,
	})
	if err != nil {
		if errors.Is(err, bench.ErrWrongDatabase) {
			return operatorInputError(err.Error())
		}
		fmt.Fprintf(os.Stderr, "bench-fast run error: %v\n", err)
		return err
	}
	if err := attachReadBenchComparison(&report, *compareFlag); err != nil {
		return err
	}

	var mdPath, jsonPath string
	basePath := strings.TrimSpace(*outputFlag)
	if basePath == "" && strings.TrimSpace(*outDirFlag) != "" {
		basePath = filepath.Join(*outDirFlag, fmt.Sprintf("%s-%s-fast", report.GeneratedAt.Format("2006-01-02"), strings.ToUpper(report.Scale)))
	}
	if basePath != "" {
		mdPath, jsonPath, err = bench.WriteReadBenchReport(basePath, report)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bench-fast write report error: %v\n", err)
			return err
		}
	}

	passedAll := true
	for _, sc := range report.Scenarios {
		for _, id := range sc.Identities {
			if id.Applicable && (!id.Passed || id.Errors > 0) {
				passedAll = false
			}
		}
	}
	summary := struct {
		Scale        string                     `json:"scale"`
		Seed         int64                      `json:"seed"`
		GitCommit    string                     `json:"gitCommit"`
		Scenarios    int                        `json:"scenarios"`
		PassedAll    bool                       `json:"passedAll"`
		SeedSeconds  float64                    `json:"seedSeconds"`
		ReadSeconds  float64                    `json:"readSeconds"`
		TotalSeconds float64                    `json:"totalSeconds"`
		Comparison   *bench.ReadBenchComparison `json:"comparison,omitempty"`
		MarkdownPath string                     `json:"markdownPath,omitempty"`
		JSONPath     string                     `json:"jsonPath,omitempty"`
	}{
		Scale:        report.Scale,
		Seed:         report.Seed,
		GitCommit:    report.GitCommit,
		Scenarios:    len(report.Scenarios),
		PassedAll:    passedAll,
		SeedSeconds:  seedSeconds,
		ReadSeconds:  report.DurationSeconds,
		TotalSeconds: time.Since(started).Seconds(),
		Comparison:   report.Comparison,
		MarkdownPath: mdPath,
		JSONPath:     jsonPath,
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(summary)
}

func runBenchWrite(ctx context.Context, dsn string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("bench-write", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	tenant := fs.String("tenant", "", "organization slug, required with multiple tenants")
	scenariosFlag := fs.String("scenarios", "all", "comma-separated write scenarios: single_project_50w, multi_project_200w, or all")
	durationFlag := fs.Duration("duration", 60*time.Second, "load duration per scenario")
	drainFlag := fs.Duration("drain-timeout", 120*time.Second, "max time to drain background queues after writers stop")
	singleWriters := fs.Int("single-writers", 50, "concurrent writers for single_project_50w")
	multiWriters := fs.Int("multi-writers", 200, "concurrent writers for multi_project_200w")
	multiProjects := fs.Int("multi-projects", 50, "number of projects for multi_project_200w")
	signoff := fs.Bool("sq6-signoff", false, "run the mixed SQ-6 workload and exact reconciliation on a fresh SQ6 fixture clone")
	outDirFlag := fs.String("out-dir", "", "directory for <date>-write-<tenant>.{md,json} report files")
	outputFlag := fs.String("output", "", "explicit output path prefix for .{md,json} report files")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return operatorInputError("usage: ones bench-write [--scenarios=all|single_project_50w,multi_project_200w] [--tenant=SLUG|--sq6-signoff] [--duration=60s] [--out-dir=DIR] [--output=PREFIX]")
	}
	if *signoff && *tenant != "" {
		return operatorInputError("--sq6-signoff requires the single-tenant SQ6 fixture and cannot be combined with --tenant")
	}
	if err := bench.ValidateDSN(dsn); err != nil {
		return operatorInputError(err.Error())
	}
	options := bench.WriteBenchOptions{
		TenantSlug:        *tenant,
		Scenarios:         bench.ParseScenarioList(*scenariosFlag),
		Duration:          *durationFlag,
		DrainTimeout:      *drainFlag,
		SingleWriters:     *singleWriters,
		MultiWriters:      *multiWriters,
		MultiProjectCount: *multiProjects,
	}
	if *signoff {
		basePath := strings.TrimSpace(*outputFlag)
		if basePath == "" && strings.TrimSpace(*outDirFlag) != "" {
			basePath = filepath.Join(strings.TrimSpace(*outDirFlag), "sq6-"+*scenariosFlag)
		}
		return runSQ6Signoff(ctx, dsn, options, basePath, out)
	}
	report, err := bench.RunWriteBench(ctx, dsn, options)
	if err != nil {
		if errors.Is(err, bench.ErrWrongDatabase) {
			return operatorInputError(err.Error())
		}
		fmt.Fprintf(os.Stderr, "bench-write error: %v\n", err)
		return err
	}

	var mdPath, jsonPath string
	basePath := strings.TrimSpace(*outputFlag)
	if basePath == "" && strings.TrimSpace(*outDirFlag) != "" {
		basePath = filepath.Join(*outDirFlag, fmt.Sprintf("%s-write-%s", report.GeneratedAt.Format("2006-01-02"), report.TenantSlug))
	}
	if basePath != "" {
		mdPath, jsonPath, err = bench.WriteWriteBenchReport(basePath, report)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bench-write write report error: %v\n", err)
			return err
		}
	}

	summary := struct {
		Scale        string                      `json:"scale"`
		TenantID     string                      `json:"tenantId"`
		TenantSlug   string                      `json:"tenantSlug"`
		GitCommit    string                      `json:"gitCommit"`
		DurationSec  float64                     `json:"durationSeconds"`
		Scenarios    []bench.WriteScenarioResult `json:"scenarios"`
		MarkdownPath string                      `json:"markdownPath,omitempty"`
		JSONPath     string                      `json:"jsonPath,omitempty"`
	}{
		Scale:        report.Scale,
		TenantID:     report.TenantID,
		TenantSlug:   report.TenantSlug,
		GitCommit:    report.GitCommit,
		DurationSec:  report.DurationSeconds,
		Scenarios:    report.Scenarios,
		MarkdownPath: mdPath,
		JSONPath:     jsonPath,
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(summary)
}

func runSQ6Signoff(ctx context.Context, dsn string, options bench.WriteBenchOptions, prefix string, out io.Writer) error {
	report, runErr := bench.RunSQ6Signoff(ctx, dsn, options)
	if runErr != nil && report.Scenario == "" {
		return runErr
	}
	payload, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("encode SQ-6 sign-off report: %w", err)
	}
	payload = append(payload, '\n')
	if prefix != "" {
		path := prefix + ".json"
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, payload, 0o644); err != nil {
			return err
		}
	}
	if _, err := out.Write(payload); err != nil {
		return err
	}
	if runErr != nil {
		return runErr
	}
	if !report.Passed {
		return errors.New("SQ-6 sign-off failed; see the report for individual checks")
	}
	return nil
}

func runBenchCommand(ctx context.Context, command string, dsn string, args []string) error {
	switch command {
	case "bench-seed":
		return runBenchSeed(ctx, dsn, args, os.Stdout)
	case "bench-run":
		return runBenchRun(ctx, dsn, args, os.Stdout)
	case "bench-write":
		return runBenchWrite(ctx, dsn, args, os.Stdout)
	case "bench-fast":
		return runBenchFast(ctx, dsn, args, os.Stdout)
	default:
		return operatorInputError("unknown benchmark command")
	}
}

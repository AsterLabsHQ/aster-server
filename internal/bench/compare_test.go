package bench

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCompareReadBenchReportsAndMarkdown(t *testing.T) {
	baseTime := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	baseline := ReadBenchReport{
		TenantID:    "tenant-01",
		TenantSlug:  "bench-s-s42",
		GeneratedAt: baseTime,
		GitCommit:   "aaa1111",
		Scale:       "S",
		Seed:        42,
		Scenarios: []ScenarioResult{
			{
				Name:        "project_list_page1",
				Label:       "单个项目工作项列表",
				Transport:   "store",
				TargetP95Ms: 200,
				Identities: []IdentityResult{
					{Identity: "admin", Applicable: true, Iterations: 100, P95Ms: 20.0, Passed: true},
					{Identity: "restricted_member", Applicable: true, Iterations: 100, P95Ms: 100.0, Passed: true},
				},
			},
			{
				Name:        "panorama_metrics_100_2d",
				Label:       "全景视图度量查询",
				Transport:   "store",
				TargetP95Ms: 1500,
				Identities: []IdentityResult{
					{Identity: "admin", Applicable: true, Iterations: 5, P95Ms: 2000.0, Passed: false},
					{Identity: "app", Applicable: false, Note: "member-only"},
				},
			},
		},
	}
	current := ReadBenchReport{
		TenantID:    "tenant-01",
		TenantSlug:  "bench-s-s42",
		GeneratedAt: baseTime.Add(time.Hour),
		GitCommit:   "bbb2222",
		Scale:       "S",
		Seed:        42,
		Scenarios: []ScenarioResult{
			{
				Name:        "project_list_page1",
				Label:       "单个项目工作项列表",
				Transport:   "store",
				TargetP95Ms: 200,
				Identities: []IdentityResult{
					// +2ms (< 5ms threshold) => STABLE
					{Identity: "admin", Applicable: true, Iterations: 100, P95Ms: 22.0, Passed: true},
					// +35ms (+35%) => REGRESSED
					{Identity: "restricted_member", Applicable: true, Iterations: 100, P95Ms: 135.0, Passed: true},
				},
			},
			{
				Name:        "panorama_metrics_100_2d",
				Label:       "全景视图度量查询",
				Transport:   "store",
				TargetP95Ms: 1500,
				Identities: []IdentityResult{
					// fail -> pass => IMPROVED
					{Identity: "admin", Applicable: true, Iterations: 20, P95Ms: 120.0, Passed: true},
					{Identity: "app", Applicable: false, Note: "member-only"},
				},
			},
		},
	}

	dir := t.TempDir()
	_, jsonPath, err := WriteReadBenchReport(filepath.Join(dir, "baseline"), baseline)
	if err != nil {
		t.Fatalf("WriteReadBenchReport: %v", err)
	}
	loaded, err := LoadReadBenchReport(jsonPath)
	if err != nil {
		t.Fatalf("LoadReadBenchReport: %v", err)
	}

	comp, err := CompareReadBenchReports(loaded, current, jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	if comp.ImprovedCount != 1 || comp.StableCount != 1 || comp.RegressedCount != 1 {
		t.Fatalf("unexpected counts: %+v", comp)
	}
	if len(comp.Rows) != 3 {
		t.Fatalf("expected 3 compared rows, got %d", len(comp.Rows))
	}
	if comp.Rows[0].Status != "STABLE" || comp.Rows[1].Status != "REGRESSED" || comp.Rows[2].Status != "IMPROVED" {
		t.Fatalf("unexpected statuses: %+v", comp.Rows)
	}

	current.Comparison = &comp
	md := FormatReadBenchMarkdown(current)
	for _, want := range []string{"## 与基线报告对比", "`aaa1111`", "**REGRESSED**", "IMPROVED", "STABLE"} {
		if !strings.Contains(md, want) {
			t.Fatalf("expected markdown comparison to contain %q:\n%s", want, md)
		}
	}
}

func TestCompareReadBenchReportsRejectsOtherFixtures(t *testing.T) {
	baseline := ReadBenchReport{Scale: "M10", Seed: 42, TenantID: "a", TenantSlug: "bench-m10-s42-t01"}
	for _, change := range []func(*ReadBenchReport){
		func(r *ReadBenchReport) { r.TenantID = "b" },
		func(r *ReadBenchReport) { r.TenantSlug = "bench-m10-s42-t02" },
		func(r *ReadBenchReport) { r.Seed++ },
		func(r *ReadBenchReport) { r.Scale = "M" },
	} {
		other := baseline
		change(&other)
		if _, err := CompareReadBenchReports(baseline, other, ""); err == nil {
			t.Fatalf("compared mismatched fixture %+v", other)
		}
	}
}

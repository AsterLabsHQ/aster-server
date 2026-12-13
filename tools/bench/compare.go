package bench

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"time"
)

// ReadBenchComparisonRow summarizes baseline vs current p95 latency for one (scenario, identity).
type ReadBenchComparisonRow struct {
	Scenario       string  `json:"scenario"`
	Label          string  `json:"label"`
	Transport      string  `json:"transport"`
	Identity       string  `json:"identity"`
	BaselineP95Ms  float64 `json:"baselineP95Ms"`
	CurrentP95Ms   float64 `json:"currentP95Ms"`
	DeltaMs        float64 `json:"deltaMs"`
	DeltaPercent   float64 `json:"deltaPercent"`
	BaselinePassed bool    `json:"baselinePassed"`
	CurrentPassed  bool    `json:"currentPassed"`
	Status         string  `json:"status"` // IMPROVED, STABLE, REGRESSED
}

// ReadBenchComparison holds a structured diff against a previous ReadBenchReport JSON file.
type ReadBenchComparison struct {
	BaselinePath        string                   `json:"baselinePath,omitempty"`
	BaselineCommit      string                   `json:"baselineCommit"`
	BaselineScale       string                   `json:"baselineScale"`
	BaselineGeneratedAt time.Time                `json:"baselineGeneratedAt"`
	ImprovedCount       int                      `json:"improvedCount"`
	StableCount         int                      `json:"stableCount"`
	RegressedCount      int                      `json:"regressedCount"`
	Rows                []ReadBenchComparisonRow `json:"rows"`
}

// LoadReadBenchReport reads a previously written ReadBenchReport JSON file.
func LoadReadBenchReport(path string) (ReadBenchReport, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ReadBenchReport{}, fmt.Errorf("read baseline report %q: %w", path, err)
	}
	var report ReadBenchReport
	if err := json.Unmarshal(raw, &report); err != nil {
		return ReadBenchReport{}, fmt.Errorf("decode baseline report %q: %w", path, err)
	}
	return report, nil
}

// CompareReadBenchReports compares like-for-like workloads on the same tenant fixture.
func CompareReadBenchReports(baseline, current ReadBenchReport, baselinePath string) (ReadBenchComparison, error) {
	if baseline.TenantID == "" || baseline.TenantSlug == "" || baseline.TenantID != current.TenantID ||
		baseline.TenantSlug != current.TenantSlug || baseline.Scale != current.Scale || baseline.Seed != current.Seed {
		return ReadBenchComparison{}, fmt.Errorf("benchmark comparison requires the same tenant, scale and seed")
	}
	type key struct {
		scenario  string
		transport string
		identity  string
	}
	baseByKey := make(map[key]IdentityResult)
	for _, sc := range baseline.Scenarios {
		for _, id := range sc.Identities {
			if !id.Applicable || id.Errors > 0 {
				continue
			}
			baseByKey[key{scenario: sc.Name, transport: sc.Transport, identity: id.Identity}] = id
		}
	}

	comp := ReadBenchComparison{
		BaselinePath:        baselinePath,
		BaselineCommit:      baseline.GitCommit,
		BaselineScale:       baseline.Scale,
		BaselineGeneratedAt: baseline.GeneratedAt,
	}
	for _, sc := range current.Scenarios {
		for _, id := range sc.Identities {
			if !id.Applicable || id.Errors > 0 {
				continue
			}
			prev, ok := baseByKey[key{scenario: sc.Name, transport: sc.Transport, identity: id.Identity}]
			if !ok {
				continue
			}
			deltaMs := id.P95Ms - prev.P95Ms
			var deltaPct float64
			if prev.P95Ms > 0 {
				deltaPct = (deltaMs / prev.P95Ms) * 100.0
			}
			status := classifyP95Delta(prev.Passed, id.Passed, deltaMs, deltaPct)
			switch status {
			case "IMPROVED":
				comp.ImprovedCount++
			case "REGRESSED":
				comp.RegressedCount++
			default:
				comp.StableCount++
			}
			comp.Rows = append(comp.Rows, ReadBenchComparisonRow{
				Scenario:       sc.Name,
				Label:          sc.Label,
				Transport:      sc.Transport,
				Identity:       id.Identity,
				BaselineP95Ms:  round2(prev.P95Ms),
				CurrentP95Ms:   round2(id.P95Ms),
				DeltaMs:        round2(deltaMs),
				DeltaPercent:   round2(deltaPct),
				BaselinePassed: prev.Passed,
				CurrentPassed:  id.Passed,
				Status:         status,
			})
		}
	}
	return comp, nil
}

func classifyP95Delta(prevPassed, currPassed bool, deltaMs, deltaPct float64) string {
	if prevPassed && !currPassed {
		return "REGRESSED"
	}
	if !prevPassed && currPassed {
		return "IMPROVED"
	}
	if deltaMs > 5.0 && deltaPct >= 20.0 {
		return "REGRESSED"
	}
	if deltaMs < -5.0 && deltaPct <= -20.0 {
		return "IMPROVED"
	}
	return "STABLE"
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

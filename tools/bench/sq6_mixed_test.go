package bench

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestSQ6MixedWorkloadAndReconciliationOnPostgres(t *testing.T) {
	baseDSN := os.Getenv("ONES_TEST_DATABASE_URL")
	if baseDSN == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to run the SQ-6 exact reconciliation test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 135*time.Second)
	defer cancel()
	db := openSeededBenchTestSchema(t, ctx, baseDSN, tinyTestScale, 42)
	manifest, err := LoadManifest(ctx, db, "")
	if err != nil {
		t.Fatal(err)
	}
	report, err := executeSQ6Mixed(ctx, db, db, manifest, manifest.ProjectIDs[:2], sq6Multi, 4, 2*time.Second, 90*time.Second)
	if err != nil {
		t.Fatalf("run small mixed scenario: %v, report %+v", err, report)
	}
	if !report.Passed || report.Read.Succeeded == 0 || report.Write.Succeeded == 0 || report.LockSampleTicks == 0 {
		t.Fatalf("small mixed scenario was not fully reconciled: %+v", report)
	}
}

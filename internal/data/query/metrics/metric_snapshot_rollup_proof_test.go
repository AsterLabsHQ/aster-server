package metrics

import (
	"strconv"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestDescendantsMetricSnapshotEvidenceBounds(t *testing.T) {
	for _, test := range []struct {
		traversed []string
		withheld  bool
		overflow  bool
		truncated bool
		code      string
	}{
		{overflow: true, code: "metric_snapshot_proof_limit"},
		{truncated: true, code: "metric_snapshot_proof_limit"},
		{withheld: true, code: "metric_snapshot_requires_public_query"},
		{code: "metric_snapshot_requires_public_query"},
	} {
		capture := newMetricPublicCapture([]string{"project"})
		err := capture.rollupRecorder("project")("origin", test.traversed, test.withheld, test.overflow, test.truncated)
		if !errs.HasCode(err, test.code) || len(capture.traversed) != 0 {
			t.Fatalf("an incomplete rollup captured evidence: err=%v evidence=%v", err, capture.traversed)
		}
	}
	capture := newMetricPublicCapture([]string{"project", "another-project"})
	for i := 0; i < maxMetricSnapshotRecords-1; i++ {
		capture.traversed[PanoramaViewRecordRef{ProjectID: "project", RecordID: strconv.Itoa(i)}] = true
	}
	if err := capture.rollupRecorder("project")("origin-without-descendants", []string{"1"}, false, false, false); err != nil {
		t.Fatalf("the exact combined bound should be allowed: %v", err)
	}
	if err := capture.rollupRecorder("another-project")("1", []string{}, false, false, false); !errs.HasCode(err, "metric_snapshot_proof_limit") {
		t.Fatalf("the same identifier in another project must count toward the global bound: %v", err)
	}
}

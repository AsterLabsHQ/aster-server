package store

import (
	"strconv"
	"testing"
)

func TestDescendantsMetricSnapshotEvidenceBounds(t *testing.T) {
	for _, test := range []struct {
		result calculatedRecordRollup
		code   string
	}{
		{calculatedRecordRollup{overflow: true}, "metric_snapshot_proof_limit"},
		{calculatedRecordRollup{evidenceOverflow: true}, "metric_snapshot_proof_limit"},
		{calculatedRecordRollup{withheld: true}, "metric_snapshot_requires_public_query"},
		{calculatedRecordRollup{}, "metric_snapshot_requires_public_query"},
	} {
		scope := metricSnapshotPlanScope{rollupRecords: make(map[metricSnapshotRollupRecord]bool)}
		if err := scope.captureRollupRecords("project", test.result); automationDomainCode(err) != test.code || len(scope.rollupRecords) != 0 {
			t.Fatalf("an incomplete rollup captured evidence: err=%v evidence=%v", err, scope.rollupRecords)
		}
	}
	scope := metricSnapshotPlanScope{rollupRecords: make(map[metricSnapshotRollupRecord]bool)}
	for i := 0; i < maxMetricSnapshotRecords-1; i++ {
		scope.rollupRecords[metricSnapshotRollupRecord{"project", strconv.Itoa(i)}] = true
	}
	if err := scope.captureRollupRecords("project", calculatedRecordRollup{id: "origin-without-descendants", traversedIDs: []string{"1"}}); err != nil {
		t.Fatalf("the exact combined bound should be allowed: %v", err)
	}
	if err := scope.captureRollupRecords("another-project", calculatedRecordRollup{id: "1", traversedIDs: []string{}}); automationDomainCode(err) != "metric_snapshot_proof_limit" {
		t.Fatalf("the same identifier in another project must count toward the global bound: %v", err)
	}
}

func TestDescendantsMetricFormulaProofIncludesSelectorAndMeasure(t *testing.T) {
	types := map[string]ProjectWorkItemType{
		"root": {ID: "root"}, "child": {ID: "child"}, "target": {ID: "target"},
	}
	relations := map[string]Relation{
		"hierarchy": {ID: "hierarchy", SourceTypeID: "root", TargetTypeID: "child", Hierarchy: true},
		"selected":  {ID: "selected", SourceTypeID: "child", TargetTypeID: "target", TargetFieldID: "selector"},
	}
	rollup := ProjectRollup{SourceTypeID: "root", Operation: rollupSum, FieldID: "amount", Path: []ProjectRollupHop{
		{Kind: rollupDescendantsHop, RelationIDs: []string{"hierarchy"}},
		{RelationID: "selected", Direction: rollupForward},
	}}
	proof, allowed := publicFormulaRollupProof("project", rollup, types, relations)
	if !allowed || len(proof.fields) != 2 || !proof.fields[metricSnapshotField{"project", "target", "selector"}] ||
		!proof.fields[metricSnapshotField{"project", "target", "amount"}] ||
		!proof.relations[metricSnapshotRelation{"project", "selected", "child", "target", "selector"}] {
		t.Fatalf("descendant formula omitted public dependencies: %+v", proof)
	}
	rollup.SourceTypeID, rollup.Path = "child", rollup.Path[1:]
	if _, allowed := publicFormulaRollupProof("project", rollup, types, relations); allowed {
		t.Fatal("ordinary relation was quietly enabled for a public formula")
	}
}

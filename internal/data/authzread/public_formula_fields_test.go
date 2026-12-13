package authzread

import (
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
)

func TestDescendantsMetricFormulaProofIncludesSelectorAndMeasure(t *testing.T) {
	types := map[string]configmodel.ProjectWorkItemType{
		"root": {ID: "root"}, "child": {ID: "child"}, "target": {ID: "target"},
	}
	relations := map[string]configmodel.Relation{
		"hierarchy": {ID: "hierarchy", SourceTypeID: "root", TargetTypeID: "child", Hierarchy: true},
		"selected":  {ID: "selected", SourceTypeID: "child", TargetTypeID: "target", TargetFieldID: "selector"},
	}
	rollup := configmodel.ProjectRollup{SourceTypeID: "root", Operation: rollupSum, FieldID: "amount", Path: []configmodel.ProjectRollupHop{
		{Kind: rollupDescendantsHop, RelationIDs: []string{"hierarchy"}},
		{RelationID: "selected", Direction: "forward"},
	}}
	proof, allowed := publicRollupCoordinates(rollup, types, relations)
	if !allowed || len(proof.fields) != 2 || !slices.Contains(proof.fields, PublicFormulaField{"target", "selector"}) ||
		!slices.Contains(proof.fields, PublicFormulaField{"target", "amount"}) ||
		!slices.Contains(proof.relations, PublicFormulaRelation{"selected", "child", "target", "selector"}) {
		t.Fatalf("descendant formula omitted public dependencies: %+v", proof)
	}
	rollup.SourceTypeID, rollup.Path = "child", rollup.Path[1:]
	if _, allowed := publicRollupCoordinates(rollup, types, relations); allowed {
		t.Fatal("ordinary relation was accepted for a public formula")
	}
}

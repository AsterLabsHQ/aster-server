package formula

import (
	"encoding/json"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

func TestEvaluateFieldsWithRollupsAndReadability(t *testing.T) {
	fields := []FieldSpec{
		{ID: "price", Kind: "number"},
		{ID: "qty", Kind: "number"},
		{
			ID:   "total",
			Kind: FieldKind,
			Formula: &configmodel.FormulaDefinition{
				ResultKind: "number",
				Expression: configmodel.FormulaExpression{
					Op: "add",
					Args: []configmodel.FormulaExpression{
						{
							Op: "multiply",
							Args: []configmodel.FormulaExpression{
								{Op: "field", FieldID: "price"},
								{Op: "field", FieldID: "qty"},
							},
						},
						{Op: "rollup", RollupID: "child_count"},
					},
				},
			},
		},
	}
	values := map[string]json.RawMessage{
		"price": json.RawMessage("12.5"),
		"qty":   json.RawMessage("4"),
	}
	rollups := map[RollupRef]Value{
		{ID: "child_count"}: DecodeValue("number", json.RawMessage("3")),
	}
	out := EvaluateFieldsWithRollups(fields, values, func(string) bool { return true }, rollups)
	if string(out["total"]) != `"53"` {
		t.Fatalf("total = %s, want \"53\"", out["total"])
	}
	// Hidden dependency must hide the formula output.
	hidden := EvaluateFieldsWithRollups(fields, values, func(id string) bool { return id != "price" }, rollups)
	if _, ok := hidden["total"]; ok {
		t.Fatalf("formula should be omitted when dependency is unreadable: %v", hidden)
	}
}

func TestDateFormulaRejectsYearZero(t *testing.T) {
	if got := DecodeValue("date", json.RawMessage(`"0000-01-01"`)); got.Kind != "" {
		t.Fatalf("year 0000 date must decode to empty value, got %+v", got)
	}
	if got := DecodeValue("date", json.RawMessage(`"2026-01-15"`)); got.Kind != "date" || got.Text != "2026-01-15" {
		t.Fatalf("valid date failed to decode: %+v", got)
	}
}

func TestPanoramaMetricFormulaEvaluation(t *testing.T) {
	factor := "100"
	measures := []viewsmodel.PanoramaMetricMeasure{
		{ID: "done", Operation: "count"},
		{ID: "total", Operation: "count"},
		{
			ID:        "rate",
			Operation: PanoramaMetricFormulaOperation,
			Formula: &viewsmodel.PanoramaMetricFormula{
				Operator: "multiply",
				Left:     viewsmodel.PanoramaMetricFormulaOperand{MeasureID: "ratio"},
				Right:    viewsmodel.PanoramaMetricFormulaOperand{Value: &factor},
			},
		},
		{
			ID:        "ratio",
			Operation: PanoramaMetricFormulaOperation,
			Formula: &viewsmodel.PanoramaMetricFormula{
				Operator: "divide",
				Left:     viewsmodel.PanoramaMetricFormulaOperand{MeasureID: "done"},
				Right:    viewsmodel.PanoramaMetricFormulaOperand{MeasureID: "total"},
			},
		},
	}
	ordered, err := OrderPanoramaMetricFormulas(measures)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := PlanPanoramaMetricFormulas(ordered)
	if err != nil {
		t.Fatal(err)
	}
	doneVal, totalVal := "1", "4"
	vals := map[string]*string{"done": &doneVal, "total": &totalVal}
	if err := EvaluatePanoramaMetricFormulas(vals, steps); err != nil {
		t.Fatal(err)
	}
	if vals["rate"] == nil || *vals["rate"] != "25" {
		t.Fatalf("rate = %v, want 25", vals["rate"])
	}
}

package configengine

import (
	"encoding/json"
	"reflect"
	"testing"

	formulaexpr "github.com/AsterLabsHQ/aster-server/internal/biz/formula"
)

func TestRollupFormulaPublication(t *testing.T) {
	for _, test := range []struct {
		name, rollupID, category, operation, boundType, resultKind, want string
	}{
		{"count", "tasks", "", rollupCount, "project", "number", ""},
		{"number sum", "tasks", "", rollupSum, "project", "number", ""},
		{"status count", "tasks", "in_progress", RollupStatusCount, "project", "number", ""},
		{"unbound formula", "tasks", "done", RollupStatusCount, "", "number", ""},
		{"missing rollup", "missing", "", rollupCount, "project", "number", "invalid_formula_reference"},
		{"wrong source", "tasks", "", rollupCount, "task", "number", "invalid_formula_reference"},
		{"wrong result type", "tasks", "", rollupCount, "project", "text", "invalid_formula"},
		{"status omitted", "tasks", "", RollupStatusCount, "project", "number", "invalid_formula"},
		{"status on count", "tasks", "todo", rollupCount, "project", "number", "invalid_formula"},
		{"status on sum", "tasks", "done", rollupSum, "project", "number", "invalid_formula"},
		{"invalid status category", "tasks", "closed", RollupStatusCount, "project", "number", "invalid_formula"},
	} {
		t.Run(test.name, func(t *testing.T) {
			definition := ProjectDefinition{Types: []ProjectWorkItemType{
				{ID: "project", Key: "project", Name: "Project"},
				{ID: "task", Key: "task", Name: "Task", IsTask: true, FieldBindings: []ProjectFieldBinding{{FieldID: "estimate"}}},
			}, Fields: []ProjectField{
				{ID: "estimate", Key: "estimate", Name: "Estimate", Kind: "number"},
				{ID: "total", Key: "total", Name: "Total", Kind: formulaFieldKind, Formula: &FormulaDefinition{
					ResultKind: test.resultKind, Expression: FormulaExpression{Op: "rollup", RollupID: test.rollupID, StatusCategory: test.category},
				}},
			}, Rollups: []ProjectRollup{{ID: "tasks", Name: "Tasks", SourceTypeID: "project", Operation: test.operation,
				Path: []ProjectRollupHop{{Kind: rollupChildrenHop, TypeID: "task"}}}},
			}
			if test.operation == rollupSum {
				definition.Rollups[0].FieldID = "estimate"
			}
			for i := range definition.Types {
				if definition.Types[i].ID == test.boundType {
					definition.Types[i].FieldBindings = append(definition.Types[i].FieldBindings, ProjectFieldBinding{FieldID: "total"})
				}
			}
			err := NormalizeProjectDefinition(&definition)
			if err == nil {
				err = ValidateProjectPublication(definition)
			}
			if (err != nil && test.want == "") || formulaTestErrCode(err) != test.want {
				t.Fatalf("publication = %v, want code %q", err, test.want)
			}
			if err == nil && test.boundType != "" {
				config := MaterializeProjectDefinition(definition)
				if _, err := NormalizeConfigWithCatalog(config, &definition); err != nil {
					t.Fatalf("managed materialization: %v", err)
				}
				if _, err := NormalizeConfigWithCatalog(config, nil); formulaTestErrCode(err) != "invalid_formula_reference" {
					t.Fatalf("missing catalog accepted rollup: %v", err)
				}
			}
		})
	}
}

func TestRollupFormulaLeafShape(t *testing.T) {
	for _, node := range []FormulaExpression{
		{Op: "rollup"},
		{Op: "rollup", RollupID: "bad id"},
		{Op: "rollup", RollupID: "tasks", FieldID: "count"},
		{Op: "rollup", RollupID: "tasks", Value: json.RawMessage(`null`)},
		{Op: "rollup", RollupID: "tasks", Kind: "number"},
		{Op: "rollup", RollupID: "tasks", Args: []FormulaExpression{formulaTestRef("tasks")}},
		{Op: "field", FieldID: "tasks", RollupID: "tasks"},
		{Op: "literal", Kind: "number", Value: json.RawMessage(`1`), StatusCategory: "todo"},
	} {
		if err := formulaexpr.NormalizeField(formulaTestField("total", "number", node)); formulaTestErrCode(err) != "invalid_formula" {
			t.Fatalf("invalid leaf %+v: %v", node, err)
		}
	}
}

func TestRollupFormulaEvaluationTreatsUnavailableAsUnreadable(t *testing.T) {
	count := formulaexpr.RollupRef{ID: "tasks", StatusCategory: "done"}
	sum := formulaexpr.RollupRef{ID: "estimates"}
	leaf := func(ref formulaexpr.RollupRef) FormulaExpression {
		return FormulaExpression{Op: "rollup", RollupID: ref.ID, StatusCategory: ref.StatusCategory}
	}
	fields := []Field{
		formulaTestField("total", "number", formulaTestOp("add", leaf(count), formulaTestLiteral("number", `0.125`))),
		formulaTestField("fallback", "number", formulaTestOp("coalesce", leaf(sum), formulaTestLiteral("number", `4`))),
		formulaTestField("transitive", "number", formulaTestOp("if", formulaTestLiteral("boolean", `true`),
			formulaTestRef("fallback"), formulaTestRef("total"))),
	}
	canRead := func(string) bool { return true }
	inputs := map[formulaexpr.RollupRef]formulaexpr.Value{count: formulaexpr.DecodeValue("number", json.RawMessage(`0`)), sum: {}}
	want := map[string]json.RawMessage{"total": json.RawMessage(`"0.125"`), "fallback": json.RawMessage(`"4"`), "transitive": json.RawMessage(`"4"`)}
	if got := formulaexpr.EvaluateFieldsWithRollups(formulaexpr.SpecsFromFields(fields), nil, canRead, inputs); !reflect.DeepEqual(got, want) {
		t.Fatalf("authorized null and zero: got %s, want %s", got, want)
	}
	delete(inputs, sum)
	delete(want, "fallback")
	delete(want, "transitive")
	if got := formulaexpr.EvaluateFieldsWithRollups(formulaexpr.SpecsFromFields(fields), nil, canRead, inputs); !reflect.DeepEqual(got, want) {
		t.Fatalf("withheld rollup bypassed by fallback: got %s, want %s", got, want)
	}
	inputs[sum] = formulaexpr.Value{}
	delete(inputs, count)
	if got := formulaexpr.EvaluateFieldsWithRollups(formulaexpr.SpecsFromFields(fields), nil, canRead, inputs); len(got) != 1 || string(got["fallback"]) != `"4"` {
		t.Fatalf("unavailable rollup was ignored in the skipped branch: %s", got)
	}
}

package configengine

import (
	"encoding/json"
	"reflect"
	"testing"

	formulaexpr "github.com/AsterLabsHQ/aster-server/internal/biz/formula"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func formulaTestRef(id string) FormulaExpression {
	return FormulaExpression{Op: "field", FieldID: id}
}

func formulaTestLiteral(kind, value string) FormulaExpression {
	return FormulaExpression{Op: "literal", Kind: kind, Value: json.RawMessage(value)}
}

func formulaTestOp(op string, args ...FormulaExpression) FormulaExpression {
	return FormulaExpression{Op: op, Args: args}
}

func formulaTestField(id, kind string, expression FormulaExpression) Field {
	return Field{ID: id, Key: id, Name: id, Kind: formulaFieldKind, Formula: &FormulaDefinition{ResultKind: kind, Expression: expression}}
}

func TestFieldFormulaExactEvaluationAndVisibility(t *testing.T) {
	ref, op, lit := formulaTestRef, formulaTestOp, formulaTestLiteral
	fields := []Field{
		{ID: "price", Kind: "number"}, {ID: "start", Kind: "date"}, {ID: "end", Kind: "date"},
		formulaTestField("total", "number", op("add", ref("price"), lit("number", `"0.00003"`))),
		formulaTestField("surcharge", "number", op("multiply", ref("total"), lit("number", `2`))),
		formulaTestField("summary", "text", op("if", op("gte", ref("surcharge"), lit("number", `10`)), lit("text", `"高"`), lit("text", `"低"`))),
		formulaTestField("days", "number", op("daysBetween", ref("start"), ref("end"))),
		formulaTestField("next", "date", op("addDays", ref("start"), lit("number", `2`))),
		formulaTestField("rounded", "number", op("round", lit("number", `-0.125`), lit("number", `2`))),
		formulaTestField("constant", "text", op("if", lit("boolean", `false`), ref("summary"), lit("text", `"ok"`))),
		formulaTestField("third", "number", op("divide", lit("number", `1`), lit("number", `3`))),
		formulaTestField("zero_divisor", "number", op("divide", lit("number", `1`), lit("number", `0`))),
	}
	formulaexpr.ValidateFields(fields, func(field Field, err error) bool { t.Fatalf("%s: %v", field.ID, err); return true })
	values := map[string]json.RawMessage{"price": json.RawMessage(`9007199254740991.00001`), "start": json.RawMessage(`"2024-02-28"`), "end": json.RawMessage(`"2024-03-02"`)}
	want := map[string]json.RawMessage{
		"total": json.RawMessage(`"9007199254740991.00004"`), "surcharge": json.RawMessage(`"18014398509481982.00008"`),
		"summary": json.RawMessage(`"高"`), "days": json.RawMessage(`"3"`), "next": json.RawMessage(`"2024-03-01"`),
		"rounded": json.RawMessage(`"-0.13"`), "constant": json.RawMessage(`"ok"`), "third": json.RawMessage(`"0.333333333333333333333333"`),
	}
	if got := formulaexpr.EvaluateFields(formulaexpr.SpecsFromFields(fields), values, func(string) bool { return true }); !reflect.DeepEqual(got, want) {
		t.Fatalf("got: %s; want: %s", got, want)
	}
	for _, id := range []string{"total", "surcharge", "summary", "constant"} {
		delete(want, id)
	}
	if got := formulaexpr.EvaluateFields(formulaexpr.SpecsFromFields(fields), values, func(id string) bool { return id != "price" }); !reflect.DeepEqual(got, want) {
		t.Fatalf("restricted results: %s; want: %s", got, want)
	}
}

func TestFieldFormulaPublicationAndReadOnly(t *testing.T) {
	ref, op, lit := formulaTestRef, formulaTestOp, formulaTestLiteral
	fields := []Field{
		formulaTestField("one", "number", ref("two")),
		formulaTestField("two", "number", ref("one")),
		formulaTestField("three", "number", ref("missing")),
		formulaTestField("four", "number", op("add", lit("date", `"2026-10-01"`), lit("number", `3`))),
	}
	got := map[string]string{}
	formulaexpr.ValidateFields(fields, func(field Field, err error) bool { got[field.ID] = formulaTestErrCode(err); return false })
	want := map[string]string{"one": "formula_cycle", "two": "formula_cycle", "three": "invalid_formula_reference", "four": "invalid_formula"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("diagnostics %v; want %v", got, want)
	}
	field := formulaTestField("cost", "number", ref("qty"))
	if err := workitemmodel.ValidateRecordFieldValue(field, json.RawMessage(`null`)); formulaTestErrCode(err) != "formula_field_read_only" {
		t.Fatalf("clearing formula: %v", err)
	}
	if err := workitemmodel.ValidateSnapshotFieldValue(field, json.RawMessage(`17`)); formulaTestErrCode(err) != "formula_field_read_only" {
		t.Fatalf("writing formula: %v", err)
	}
	field.Required = true
	if err := formulaexpr.NormalizeField(field); formulaTestErrCode(err) != "formula_field_read_only" {
		t.Fatalf("required formula: %v", err)
	}
	field = formulaTestField("cost", "number", op("add", lit("number", `"1e50000000"`), lit("number", `2`)))
	if err := formulaexpr.NormalizeField(field); formulaTestErrCode(err) != "invalid_formula" {
		t.Fatalf("unbounded literal: %v", err)
	}
}

func TestFieldFormulaImportRewritesDependencies(t *testing.T) {
	field := ProjectField{ID: "total", Key: "total", Name: "Total", Kind: formulaFieldKind,
		Formula: &FormulaDefinition{ResultKind: "number", Expression: formulaTestOp("multiply", formulaTestRef("qty"), formulaTestRef("price"))}}
	config := ProjectDefinition{Fields: []ProjectField{field}}
	component := ProjectImportComponents(config)[0]
	want := []ProjectTemplateImportReference{{Kind: "field", ID: "qty"}, {Kind: "field", ID: "price"}}
	if !reflect.DeepEqual(component.Dependencies, want) {
		t.Fatalf("dependencies: %+v", component.Dependencies)
	}
	changed := RewriteProjectImportComponent(component, map[ProjectTemplateImportReference]string{want[0]: "adjusted"}, field.Key, field.Name)
	if changed.Definition.(ProjectField).Formula.Expression.Args[0].FieldID != "adjusted" || field.Formula.Expression.Args[0].FieldID != "qty" {
		t.Fatalf("expression was not independently rewritten: %+v", changed)
	}
}

func TestFieldFormulaAutomationReferences(t *testing.T) {
	plain := Field{ID: "price", Kind: "number"}
	derived := formulaTestField("cost", "number", formulaTestRef("price"))
	kind := Type{ID: "quote", Fields: []Field{plain, derived}}
	trigger := AutomationTrigger{EventType: "work_item.updated", TypeID: kind.ID, FieldID: plain.ID}
	action := AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{plain.ID: json.RawMessage(`1`)}}
	check := func(candidate AutomationTrigger, conditions []AutomationCondition, writes AutomationAction, want string) {
		t.Helper()
		if err := ValidateAutomationRuleReferences(map[string]Type{kind.ID: kind}, nil, candidate, "all", conditions, []AutomationAction{writes}); formulaTestErrCode(err) != want {
			t.Fatalf("rule validation: got %v, want %q", err, want)
		}
		preset := AutomationTemplate{ID: "rule", Name: "更新报价", Trigger: candidate, Conditions: conditions, Actions: []AutomationAction{writes}}
		if err := ValidateAutomationTemplates([]AutomationTemplate{preset}, []Type{kind}, nil); formulaTestErrCode(err) != want {
			t.Fatalf("template validation: got %v, want %q", err, want)
		}
	}
	check(trigger, nil, action, "")
	check(trigger, []AutomationCondition{{FieldID: derived.ID, Operator: "eq", Value: json.RawMessage(`1`)}}, action, "invalid_automation_definition")
	check(trigger, nil, AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{derived.ID: json.RawMessage(`null`)}}, "invalid_automation_definition")
	trigger.FieldID = derived.ID
	check(trigger, nil, action, "invalid_automation_definition")
}

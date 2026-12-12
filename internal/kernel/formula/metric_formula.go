package formula

import (
	"encoding/json"
	"errors"
	"math/big"
	"strconv"
	"strings"

	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/validate"
)

const (
	PanoramaMetricFormulaOperation = "formula"
	PanoramaMetricRecurringDigits  = 12
	MaxPanoramaMetricRationalBits  = 131072
	MaxPanoramaMetricScalarBytes   = 4096
)

// InvalidPanoramaMetricFormula returns the standard 400 error for invalid panorama metric formulas.
func InvalidPanoramaMetricFormula(message string) error {
	return errs.Invalid("invalid_panorama_metric_formula", message)
}

// PanoramaMetricValueLimit returns the standard 400 error when metric arithmetic overflows configured limits.
func PanoramaMetricValueLimit() error {
	return errs.Invalid("panorama_metric_value_limit", "全景指标的数值超过计算上限，请缩小查询范围或调整指标")
}

// NormalizePanoramaMetricNumericKey validates and canonicalizes a decimal string operand.
func NormalizePanoramaMetricNumericKey(value string) (string, bool) {
	var number json.Number
	if err := json.Unmarshal([]byte(value), &number); err != nil || number.String() != value ||
		value == "" || (value[0] != '-' && (value[0] < '0' || value[0] > '9')) {
		return "", false
	}
	normalized, err := validate.NormalizeCanonicalJSONNumber(value)
	return normalized, err == nil
}

// NormalizePanoramaMetricFormula validates and normalizes one panorama metric formula measure.
func NormalizePanoramaMetricFormula(measure viewscontract.PanoramaMetricMeasure) (*viewscontract.PanoramaMetricFormula, error) {
	if measure.Formula == nil || measure.ColumnID != "" || measure.Filter != nil {
		return nil, InvalidPanoramaMetricFormula("公式指标须提供公式，不设置聚合列或独立筛选条件")
	}
	formula := *measure.Formula
	switch formula.Operator {
	case "add", "subtract", "multiply", "divide":
	default:
		return nil, InvalidPanoramaMetricFormula("公式指标仅支持加、减、乘、除")
	}
	var err error
	formula.Left, err = NormalizePanoramaMetricFormulaOperand(formula.Left)
	if err != nil {
		return nil, err
	}
	formula.Right, err = NormalizePanoramaMetricFormulaOperand(formula.Right)
	if err != nil {
		return nil, err
	}
	return &formula, nil
}

// NormalizePanoramaMetricFormulaOperand validates and expands one formula operand.
func NormalizePanoramaMetricFormulaOperand(operand viewscontract.PanoramaMetricFormulaOperand) (viewscontract.PanoramaMetricFormulaOperand, error) {
	if operand.Value == nil && validate.ConfigIdentifier(operand.MeasureID) {
		return operand, nil
	}
	if operand.Value == nil || operand.MeasureID != "" {
		return viewscontract.PanoramaMetricFormulaOperand{}, InvalidPanoramaMetricFormula("公式操作数须选择一个指标或十进制常量")
	}
	if len(*operand.Value) > MaxPanoramaMetricScalarBytes {
		return viewscontract.PanoramaMetricFormulaOperand{}, InvalidPanoramaMetricFormula("公式常量超过 4096 字节")
	}
	value, valid := NormalizePanoramaMetricNumericKey(*operand.Value)
	if !valid {
		return viewscontract.PanoramaMetricFormulaOperand{}, InvalidPanoramaMetricFormula("公式常量须为有效的十进制数")
	}
	coefficient, exponentText, _ := strings.Cut(value, "e")
	exponent, _ := strconv.Atoi(exponentText)
	digits := strings.TrimPrefix(coefficient, "-")
	sign := coefficient[:len(coefficient)-len(digits)]
	point := len(digits) + exponent
	expandedSize := point
	if exponent < 0 {
		expandedSize = max(len(digits)+1, 2-exponent)
	}
	if expandedSize+len(sign) > MaxPanoramaMetricScalarBytes {
		return viewscontract.PanoramaMetricFormulaOperand{}, InvalidPanoramaMetricFormula("公式常量展开后超过 4096 字节")
	}
	switch {
	case exponent >= 0:
		value = coefficient + strings.Repeat("0", exponent)
	case point > 0:
		value = sign + digits[:point] + "." + digits[point:]
	default:
		value = sign + "0." + strings.Repeat("0", -point) + digits
	}
	operand.Value = &value
	return operand, nil
}

// PanoramaMetricFormulaDependencies returns the two referenced measure IDs of a metric formula.
func PanoramaMetricFormulaDependencies(formula *viewscontract.PanoramaMetricFormula) [2]string {
	return [2]string{formula.Left.MeasureID, formula.Right.MeasureID}
}

// OrderPanoramaMetricFormulas topologically sorts formula measures and rejects cycles or unknown dependencies.
func OrderPanoramaMetricFormulas(measures []viewscontract.PanoramaMetricMeasure) ([]viewscontract.PanoramaMetricMeasure, error) {
	byID := validate.IndexBy(measures, func(measure viewscontract.PanoramaMetricMeasure) string { return measure.ID })
	visiting, ready := make(map[string]bool, len(measures)), make(map[string]bool, len(measures))
	var ordered []viewscontract.PanoramaMetricMeasure
	var visit func(viewscontract.PanoramaMetricMeasure) error
	visit = func(measure viewscontract.PanoramaMetricMeasure) error {
		if measure.Formula == nil || ready[measure.ID] {
			return nil
		}
		if visiting[measure.ID] {
			return InvalidPanoramaMetricFormula("公式指标不能循环引用")
		}
		visiting[measure.ID] = true
		for _, dependencyID := range PanoramaMetricFormulaDependencies(measure.Formula) {
			if dependencyID == "" {
				continue
			}
			dependency, exists := byID[dependencyID]
			if !exists {
				return InvalidPanoramaMetricFormula("公式引用了不存在的指标")
			}
			if err := visit(dependency); err != nil {
				return err
			}
		}
		delete(visiting, measure.ID)
		ready[measure.ID] = true
		ordered = append(ordered, measure)
		return nil
	}
	for _, measure := range measures {
		if err := visit(measure); err != nil {
			return nil, err
		}
	}
	return ordered, nil
}

// PanoramaMetricBaseMeasures returns the non-formula base measures transitively required by target.
func PanoramaMetricBaseMeasures(measures []viewscontract.PanoramaMetricMeasure, target viewscontract.PanoramaMetricMeasure) []viewscontract.PanoramaMetricMeasure {
	byID := validate.IndexBy(measures, func(measure viewscontract.PanoramaMetricMeasure) string { return measure.ID })
	reachable := make(map[string]bool, len(measures))
	var visit func(viewscontract.PanoramaMetricMeasure)
	visit = func(measure viewscontract.PanoramaMetricMeasure) {
		if reachable[measure.ID] {
			return
		}
		reachable[measure.ID] = true
		if measure.Formula != nil {
			for _, dependencyID := range PanoramaMetricFormulaDependencies(measure.Formula) {
				if dependencyID != "" {
					visit(byID[dependencyID])
				}
			}
		}
	}
	visit(target)
	result := make([]viewscontract.PanoramaMetricMeasure, 0, len(reachable))
	for _, measure := range measures {
		if measure.Formula == nil && reachable[measure.ID] {
			result = append(result, measure)
		}
	}
	return result
}

// PanoramaMetricFormulaStep holds a compiled panorama metric formula step.
type PanoramaMetricFormulaStep struct {
	Measure   viewscontract.PanoramaMetricMeasure
	Constants [2]*big.Rat
}

// PlanPanoramaMetricFormulas compiles topologically ordered formula measures into evaluation steps.
func PlanPanoramaMetricFormulas(ordered []viewscontract.PanoramaMetricMeasure) ([]PanoramaMetricFormulaStep, error) {
	steps := make([]PanoramaMetricFormulaStep, 0, len(ordered))
	for _, measure := range ordered {
		step := PanoramaMetricFormulaStep{Measure: measure}
		form := measure.Formula
		for i, operand := range [2]viewscontract.PanoramaMetricFormulaOperand{form.Left, form.Right} {
			if operand.Value != nil {
				var valid bool
				step.Constants[i], valid = new(big.Rat).SetString(*operand.Value)
				if !valid {
					return nil, InvalidPanoramaMetricFormula("公式常量须为有效的十进制数")
				}
			}
		}
		steps = append(steps, step)
	}
	return steps, nil
}

// EvaluatePanoramaMetricFormulas evaluates planned formula steps into values in-place.
func EvaluatePanoramaMetricFormulas(values map[string]*string, steps []PanoramaMetricFormulaStep) error {
	if len(steps) == 0 {
		return nil
	}
	exactValues := make(map[string]*big.Rat, len(values)+len(steps))
	for id, text := range values {
		if text == nil {
			continue
		}
		number, valid := new(big.Rat).SetString(*text)
		if !valid {
			return errors.New("panorama aggregate did not return a decimal value")
		}
		exactValues[id] = number
	}
	for _, step := range steps {
		formula := step.Measure.Formula
		operands := step.Constants
		for i, id := range PanoramaMetricFormulaDependencies(formula) {
			if id != "" {
				operands[i] = exactValues[id]
			}
		}
		number := ApplyPanoramaMetricArithmetic(formula.Operator, operands[0], operands[1])
		if number == nil {
			values[step.Measure.ID] = nil
			continue
		}
		if number.Num().BitLen() > MaxPanoramaMetricRationalBits || number.Denom().BitLen() > MaxPanoramaMetricRationalBits {
			return PanoramaMetricValueLimit()
		}
		exactValues[step.Measure.ID] = number
		text, err := FormatPanoramaMetricValue(number)
		if err != nil {
			return err
		}
		values[step.Measure.ID] = &text
	}
	return nil
}

// ApplyPanoramaMetricArithmetic applies one arithmetic operator to rational operands.
func ApplyPanoramaMetricArithmetic(operator string, left, right *big.Rat) *big.Rat {
	if left == nil || right == nil {
		return nil
	}
	result := new(big.Rat)
	switch operator {
	case "add":
		return result.Add(left, right)
	case "subtract":
		return result.Sub(left, right)
	case "multiply":
		return result.Mul(left, right)
	case "divide":
		if right.Sign() != 0 {
			return result.Quo(left, right)
		}
	}
	return nil
}

// FormatPanoramaMetricValue formats an exact rational metric value within scalar byte limits.
func FormatPanoramaMetricValue(number *big.Rat) (string, error) {
	digits, exact := number.FloatPrec()
	if !exact {
		digits = PanoramaMetricRecurringDigits
	}
	if digits >= MaxPanoramaMetricScalarBytes {
		return "", PanoramaMetricValueLimit()
	}
	text := number.FloatString(digits)
	if !exact {
		text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
		if text == "-0" {
			text = "0"
		}
	}
	if len(text) > MaxPanoramaMetricScalarBytes {
		return "", PanoramaMetricValueLimit()
	}
	return text, nil
}

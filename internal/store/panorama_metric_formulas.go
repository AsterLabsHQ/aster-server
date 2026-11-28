package store

import (
	"errors"
	"math/big"
	"strconv"
	"strings"
)

const (
	panoramaMetricFormulaOperation = "formula"
	panoramaMetricRecurringDigits  = 12
	// Repeated products and quotients can expand exact intermediate fractions
	// even when all leaf values and formatted results fit the scalar limit.
	maxPanoramaMetricRationalBits = 131072
)

type PanoramaMetricFormula struct {
	Operator string                       `json:"operator"`
	Left     PanoramaMetricFormulaOperand `json:"left"`
	Right    PanoramaMetricFormulaOperand `json:"right"`
}

type PanoramaMetricFormulaOperand struct {
	MeasureID string  `json:"measureId,omitempty"`
	Value     *string `json:"value,omitempty"`
}

func invalidPanoramaMetricFormula(message string) error {
	return invalid("invalid_panorama_metric_formula", message)
}

func normalizePanoramaMetricFormula(measure PanoramaMetricMeasure) (*PanoramaMetricFormula, error) {
	if measure.Formula == nil || measure.ColumnID != "" || measure.Filter != nil {
		return nil, invalidPanoramaMetricFormula("公式指标须提供公式，不设置聚合列或独立筛选条件")
	}
	formula := *measure.Formula
	switch formula.Operator {
	case "add", "subtract", "multiply", "divide":
	default:
		return nil, invalidPanoramaMetricFormula("公式指标仅支持加、减、乘、除")
	}
	var err error
	formula.Left, err = normalizePanoramaMetricFormulaOperand(formula.Left)
	if err != nil {
		return nil, err
	}
	formula.Right, err = normalizePanoramaMetricFormulaOperand(formula.Right)
	if err != nil {
		return nil, err
	}
	return &formula, nil
}

func normalizePanoramaMetricFormulaOperand(operand PanoramaMetricFormulaOperand) (PanoramaMetricFormulaOperand, error) {
	if operand.Value == nil && configIdentifier.MatchString(operand.MeasureID) {
		return operand, nil
	}
	if operand.Value == nil || operand.MeasureID != "" {
		return PanoramaMetricFormulaOperand{}, invalidPanoramaMetricFormula("公式操作数须选择一个指标或十进制常量")
	}
	if len(*operand.Value) > maxPanoramaMetricScalarBytes {
		return PanoramaMetricFormulaOperand{}, invalidPanoramaMetricFormula("公式常量超过 4096 字节")
	}
	value, valid := normalizePanoramaMetricNumericKey(*operand.Value)
	if !valid {
		return PanoramaMetricFormulaOperand{}, invalidPanoramaMetricFormula("公式常量须为有效的十进制数")
	}
	// Check expanded decimal size before asking big.Rat to allocate a power of ten.
	coefficient, exponentText, _ := strings.Cut(value, "e")
	exponent, _ := strconv.Atoi(exponentText) // Empty for integral coefficients.
	digits := strings.TrimPrefix(coefficient, "-")
	sign := coefficient[:len(coefficient)-len(digits)]
	point := len(digits) + exponent
	expandedSize := point
	if exponent < 0 {
		expandedSize = max(len(digits)+1, 2-exponent)
	}
	if expandedSize+len(sign) > maxPanoramaMetricScalarBytes {
		return PanoramaMetricFormulaOperand{}, invalidPanoramaMetricFormula("公式常量展开后超过 4096 字节")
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

func panoramaMetricFormulaDependencies(formula *PanoramaMetricFormula) [2]string {
	return [2]string{formula.Left.MeasureID, formula.Right.MeasureID}
}

func orderPanoramaMetricFormulas(measures []PanoramaMetricMeasure) ([]PanoramaMetricMeasure, error) {
	byID := indexBy(measures, func(measure PanoramaMetricMeasure) string { return measure.ID })
	visiting, ready := make(map[string]bool, len(measures)), make(map[string]bool, len(measures))
	var ordered []PanoramaMetricMeasure
	var visit func(PanoramaMetricMeasure) error
	visit = func(measure PanoramaMetricMeasure) error {
		if measure.Formula == nil || ready[measure.ID] {
			return nil
		}
		if visiting[measure.ID] {
			return invalidPanoramaMetricFormula("公式指标不能循环引用")
		}
		visiting[measure.ID] = true
		for _, dependencyID := range panoramaMetricFormulaDependencies(measure.Formula) {
			if dependencyID == "" {
				continue
			}
			dependency, exists := byID[dependencyID]
			if !exists {
				return invalidPanoramaMetricFormula("公式引用了不存在的指标")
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

// Drilldown follows the validated dependency graph and returns only base measures,
// in declaration order. Each base measure keeps its independent filter.
func panoramaMetricBaseMeasures(measures []PanoramaMetricMeasure, target PanoramaMetricMeasure) []PanoramaMetricMeasure {
	byID := indexBy(measures, func(measure PanoramaMetricMeasure) string { return measure.ID })
	reachable := make(map[string]bool, len(measures))
	var visit func(PanoramaMetricMeasure)
	visit = func(measure PanoramaMetricMeasure) {
		if reachable[measure.ID] {
			return
		}
		reachable[measure.ID] = true
		if measure.Formula != nil {
			for _, dependencyID := range panoramaMetricFormulaDependencies(measure.Formula) {
				if dependencyID != "" {
					visit(byID[dependencyID])
				}
			}
		}
	}
	visit(target)
	result := make([]PanoramaMetricMeasure, 0, len(reachable))
	for _, measure := range measures {
		if measure.Formula == nil && reachable[measure.ID] {
			result = append(result, measure)
		}
	}
	return result
}

type panoramaMetricFormulaStep struct {
	measure   PanoramaMetricMeasure
	constants [2]*big.Rat
}

func planPanoramaMetricFormulas(ordered []PanoramaMetricMeasure) ([]panoramaMetricFormulaStep, error) {
	steps := make([]panoramaMetricFormulaStep, 0, len(ordered))
	for _, measure := range ordered {
		step := panoramaMetricFormulaStep{measure: measure}
		form := measure.Formula
		for i, operand := range [2]PanoramaMetricFormulaOperand{form.Left, form.Right} {
			if operand.Value != nil {
				var valid bool
				step.constants[i], valid = new(big.Rat).SetString(*operand.Value)
				if !valid {
					return nil, invalidPanoramaMetricFormula("公式常量须为有效的十进制数")
				}
			}
		}
		steps = append(steps, step)
	}
	return steps, nil
}

func evaluatePanoramaMetricFormulas(values map[string]*string, steps []panoramaMetricFormulaStep) error {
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
		formula := step.measure.Formula
		operands := step.constants
		for i, id := range panoramaMetricFormulaDependencies(formula) {
			if id != "" {
				operands[i] = exactValues[id]
			}
		}
		number := applyPanoramaMetricArithmetic(formula.Operator, operands[0], operands[1])
		if number == nil {
			values[step.measure.ID] = nil
			continue
		}
		if number.Num().BitLen() > maxPanoramaMetricRationalBits || number.Denom().BitLen() > maxPanoramaMetricRationalBits {
			return panoramaMetricValueLimit()
		}
		// Subsequent formulas consume exact rational values, independent of the
		// precision used to serialize this measure's result.
		exactValues[step.measure.ID] = number
		text, err := formatPanoramaMetricFormulaValue(number)
		if err != nil {
			return err
		}
		values[step.measure.ID] = &text
	}
	return nil
}

func applyPanoramaMetricArithmetic(operator string, left, right *big.Rat) *big.Rat {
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

func formatPanoramaMetricFormulaValue(number *big.Rat) (string, error) {
	digits, exact := number.FloatPrec()
	if !exact {
		digits = panoramaMetricRecurringDigits
	}
	if digits >= maxPanoramaMetricScalarBytes {
		return "", panoramaMetricValueLimit()
	}
	text := number.FloatString(digits)
	if !exact {
		text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
		if text == "-0" {
			text = "0"
		}
	}
	if len(text) > maxPanoramaMetricScalarBytes {
		return "", panoramaMetricValueLimit()
	}
	return text, nil
}

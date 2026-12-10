package store

import (
	"math/big"

	"ones.local/backend/internal/formulakit"
	"ones.local/backend/internal/viewskit"
)

const panoramaMetricFormulaOperation = formulakit.PanoramaMetricFormulaOperation

type (
	PanoramaMetricFormula        = viewskit.PanoramaMetricFormula
	PanoramaMetricFormulaOperand = viewskit.PanoramaMetricFormulaOperand
	panoramaMetricFormulaStep    = formulakit.PanoramaMetricFormulaStep
)

func invalidPanoramaMetricFormula(message string) error {
	return formulakit.InvalidPanoramaMetricFormula(message)
}

func normalizePanoramaMetricFormula(measure PanoramaMetricMeasure) (*PanoramaMetricFormula, error) {
	return formulakit.NormalizePanoramaMetricFormula(measure)
}

func panoramaMetricFormulaDependencies(formula *PanoramaMetricFormula) [2]string {
	return formulakit.PanoramaMetricFormulaDependencies(formula)
}

func orderPanoramaMetricFormulas(measures []PanoramaMetricMeasure) ([]PanoramaMetricMeasure, error) {
	return formulakit.OrderPanoramaMetricFormulas(measures)
}

func planPanoramaMetricFormulas(ordered []PanoramaMetricMeasure) ([]panoramaMetricFormulaStep, error) {
	return formulakit.PlanPanoramaMetricFormulas(ordered)
}

func evaluatePanoramaMetricFormulas(values map[string]*string, steps []panoramaMetricFormulaStep) error {
	return formulakit.EvaluatePanoramaMetricFormulas(values, steps)
}

func formatPanoramaMetricFormulaValue(number *big.Rat) (string, error) {
	return formulakit.FormatPanoramaMetricValue(number)
}

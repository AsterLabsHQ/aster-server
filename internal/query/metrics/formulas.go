package metrics

import (
	"math/big"

	"ones.local/backend/internal/formulakit"
	"ones.local/backend/internal/viewskit"
)

const panoramaMetricFormulaOperation = formulakit.PanoramaMetricFormulaOperation

type panoramaMetricFormulaStep = formulakit.PanoramaMetricFormulaStep

func toViewskitMeasure(measure PanoramaMetricMeasure) viewskit.PanoramaMetricMeasure {
	converted := viewskit.PanoramaMetricMeasure{
		ID:        measure.ID,
		Operation: measure.Operation,
		ColumnID:  measure.ColumnID,
		Formula:   measure.Formula,
	}
	if measure.Filter != nil {
		converted.Filter = &viewskit.RecordQueryFilter{}
	}
	return converted
}

func toViewskitMeasures(measures []PanoramaMetricMeasure) []viewskit.PanoramaMetricMeasure {
	converted := make([]viewskit.PanoramaMetricMeasure, len(measures))
	for i, measure := range measures {
		converted[i] = toViewskitMeasure(measure)
	}
	return converted
}

func invalidPanoramaMetricFormula(message string) error {
	return formulakit.InvalidPanoramaMetricFormula(message)
}

func panoramaMetricValueLimit() error {
	return formulakit.PanoramaMetricValueLimit()
}

func normalizePanoramaMetricNumericKey(value string) (string, bool) {
	return formulakit.NormalizePanoramaMetricNumericKey(value)
}

func normalizePanoramaMetricFormula(measure PanoramaMetricMeasure) (*PanoramaMetricFormula, error) {
	return formulakit.NormalizePanoramaMetricFormula(toViewskitMeasure(measure))
}

func panoramaMetricFormulaDependencies(formula *PanoramaMetricFormula) [2]string {
	return formulakit.PanoramaMetricFormulaDependencies(formula)
}

func orderPanoramaMetricFormulas(measures []PanoramaMetricMeasure) ([]PanoramaMetricMeasure, error) {
	ordered, err := formulakit.OrderPanoramaMetricFormulas(toViewskitMeasures(measures))
	if err != nil {
		return nil, err
	}
	byID := indexBy(measures, func(measure PanoramaMetricMeasure) string { return measure.ID })
	result := make([]PanoramaMetricMeasure, len(ordered))
	for i, item := range ordered {
		result[i] = byID[item.ID]
	}
	return result, nil
}

func panoramaMetricBaseMeasures(measures []PanoramaMetricMeasure, target PanoramaMetricMeasure) []PanoramaMetricMeasure {
	base := formulakit.PanoramaMetricBaseMeasures(toViewskitMeasures(measures), toViewskitMeasure(target))
	byID := indexBy(measures, func(measure PanoramaMetricMeasure) string { return measure.ID })
	result := make([]PanoramaMetricMeasure, len(base))
	for i, item := range base {
		result[i] = byID[item.ID]
	}
	return result
}

func planPanoramaMetricFormulas(ordered []PanoramaMetricMeasure) ([]panoramaMetricFormulaStep, error) {
	return formulakit.PlanPanoramaMetricFormulas(toViewskitMeasures(ordered))
}

func evaluatePanoramaMetricFormulas(values map[string]*string, steps []panoramaMetricFormulaStep) error {
	return formulakit.EvaluatePanoramaMetricFormulas(values, steps)
}

func formatPanoramaMetricFormulaValue(number *big.Rat) (string, error) {
	return formulakit.FormatPanoramaMetricValue(number)
}

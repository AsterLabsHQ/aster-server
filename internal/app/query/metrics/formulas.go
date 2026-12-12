package metrics

import (
	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/kernel/formula"
)

const panoramaMetricFormulaOperation = formula.PanoramaMetricFormulaOperation

type panoramaMetricFormulaStep = formula.PanoramaMetricFormulaStep

func toViewskitMeasure(measure PanoramaMetricMeasure) viewscontract.PanoramaMetricMeasure {
	converted := viewscontract.PanoramaMetricMeasure{
		ID:        measure.ID,
		Operation: measure.Operation,
		ColumnID:  measure.ColumnID,
		Formula:   measure.Formula,
	}
	if measure.Filter != nil {
		converted.Filter = &viewscontract.RecordQueryFilter{}
	}
	return converted
}

func toViewskitMeasures(measures []PanoramaMetricMeasure) []viewscontract.PanoramaMetricMeasure {
	converted := make([]viewscontract.PanoramaMetricMeasure, len(measures))
	for i, measure := range measures {
		converted[i] = toViewskitMeasure(measure)
	}
	return converted
}

func invalidPanoramaMetricFormula(message string) error {
	return formula.InvalidPanoramaMetricFormula(message)
}

func panoramaMetricValueLimit() error {
	return formula.PanoramaMetricValueLimit()
}

func normalizePanoramaMetricNumericKey(value string) (string, bool) {
	return formula.NormalizePanoramaMetricNumericKey(value)
}

func normalizePanoramaMetricFormula(measure PanoramaMetricMeasure) (*PanoramaMetricFormula, error) {
	return formula.NormalizePanoramaMetricFormula(toViewskitMeasure(measure))
}

func orderPanoramaMetricFormulas(measures []PanoramaMetricMeasure) ([]PanoramaMetricMeasure, error) {
	ordered, err := formula.OrderPanoramaMetricFormulas(toViewskitMeasures(measures))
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
	base := formula.PanoramaMetricBaseMeasures(toViewskitMeasures(measures), toViewskitMeasure(target))
	byID := indexBy(measures, func(measure PanoramaMetricMeasure) string { return measure.ID })
	result := make([]PanoramaMetricMeasure, len(base))
	for i, item := range base {
		result[i] = byID[item.ID]
	}
	return result
}

func planPanoramaMetricFormulas(ordered []PanoramaMetricMeasure) ([]panoramaMetricFormulaStep, error) {
	return formula.PlanPanoramaMetricFormulas(toViewskitMeasures(ordered))
}

func evaluatePanoramaMetricFormulas(values map[string]*string, steps []panoramaMetricFormulaStep) error {
	return formula.EvaluatePanoramaMetricFormulas(values, steps)
}

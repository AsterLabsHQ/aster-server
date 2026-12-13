package metrics

import (
	formulaexpr "github.com/AsterLabsHQ/aster-server/internal/biz/formula"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

const panoramaMetricFormulaOperation = formulaexpr.PanoramaMetricFormulaOperation

type panoramaMetricFormulaStep = formulaexpr.PanoramaMetricFormulaStep

func toViewskitMeasure(measure PanoramaMetricMeasure) viewsmodel.PanoramaMetricMeasure {
	converted := viewsmodel.PanoramaMetricMeasure{
		ID:        measure.ID,
		Operation: measure.Operation,
		ColumnID:  measure.ColumnID,
		Formula:   measure.Formula,
	}
	if measure.Filter != nil {
		converted.Filter = &viewsmodel.RecordQueryFilter{}
	}
	return converted
}

func toViewskitMeasures(measures []PanoramaMetricMeasure) []viewsmodel.PanoramaMetricMeasure {
	converted := make([]viewsmodel.PanoramaMetricMeasure, len(measures))
	for i, measure := range measures {
		converted[i] = toViewskitMeasure(measure)
	}
	return converted
}

func invalidPanoramaMetricFormula(message string) error {
	return formulaexpr.InvalidPanoramaMetricFormula(message)
}

func panoramaMetricValueLimit() error {
	return formulaexpr.PanoramaMetricValueLimit()
}

func normalizePanoramaMetricNumericKey(value string) (string, bool) {
	return formulaexpr.NormalizePanoramaMetricNumericKey(value)
}

func normalizePanoramaMetricFormula(measure PanoramaMetricMeasure) (*PanoramaMetricFormula, error) {
	return formulaexpr.NormalizePanoramaMetricFormula(toViewskitMeasure(measure))
}

func orderPanoramaMetricFormulas(measures []PanoramaMetricMeasure) ([]PanoramaMetricMeasure, error) {
	ordered, err := formulaexpr.OrderPanoramaMetricFormulas(toViewskitMeasures(measures))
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
	base := formulaexpr.PanoramaMetricBaseMeasures(toViewskitMeasures(measures), toViewskitMeasure(target))
	byID := indexBy(measures, func(measure PanoramaMetricMeasure) string { return measure.ID })
	result := make([]PanoramaMetricMeasure, len(base))
	for i, item := range base {
		result[i] = byID[item.ID]
	}
	return result
}

func planPanoramaMetricFormulas(ordered []PanoramaMetricMeasure) ([]panoramaMetricFormulaStep, error) {
	return formulaexpr.PlanPanoramaMetricFormulas(toViewskitMeasures(ordered))
}

func evaluatePanoramaMetricFormulas(values map[string]*string, steps []panoramaMetricFormulaStep) error {
	return formulaexpr.EvaluatePanoramaMetricFormulas(values, steps)
}

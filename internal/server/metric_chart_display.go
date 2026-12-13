package server

import (
	"encoding/json"
	"errors"
)

const maxPanoramaMetricDimensions = 4

func validateMetricChartDisplayJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "type", "dimensions", "measureIds", "sort", "topN", "showValues", "pivot"); err != nil {
		return err
	}
	var input struct {
		Type       string          `json:"type"`
		Dimensions json.RawMessage `json:"dimensions"`
		MeasureIDs json.RawMessage `json:"measureIds"`
		Sort       json.RawMessage `json:"sort"`
		TopN       *int            `json:"topN"`
		ShowValues bool            `json:"showValues"`
		Pivot      json.RawMessage `json:"pivot"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	switch input.Type {
	case "bar", "line", "horizontal_bar", "area", "donut", "funnel", "indicator", "table", "pivot":
	default:
		return errors.New("invalid chart display type")
	}
	if input.Dimensions != nil {
		if err := validateMetricChartDimensionIndices(input.Dimensions, 0, maxPanoramaMetricDimensions); err != nil {
			return err
		}
	}
	if input.MeasureIDs != nil {
		if err := validatePlanningIdentifierList(input.MeasureIDs, 0, 8, validIdentifier); err != nil {
			return err
		}
	}
	if input.Sort != nil {
		if err := validateMetricChartSortJSON(input.Sort); err != nil {
			return err
		}
	}
	if input.TopN != nil && (*input.TopN < 1 || *input.TopN > 200) {
		return errors.New("chart topN must be an integer between 1 and 200")
	}
	if input.Type == "indicator" && (input.Sort != nil || input.TopN != nil) {
		return errors.New("indicator charts do not accept sort or topN")
	}
	if input.Type == "pivot" {
		return validateMetricChartPivotJSON(input.Pivot)
	}
	if input.Pivot != nil {
		return errors.New("pivot axes require a pivot chart")
	}
	return nil
}

func validateMetricChartDimensionIndices(raw []byte, minimum, maximum int) error {
	var indices []*int
	if err := json.Unmarshal(raw, &indices); err != nil {
		return err
	}
	if len(indices) < minimum || len(indices) > maximum {
		return errors.New("invalid chart dimension mapping length")
	}
	var seen [maxPanoramaMetricDimensions]bool
	for _, index := range indices {
		if index == nil || *index < 0 || *index >= maxPanoramaMetricDimensions || seen[*index] {
			return errors.New("chart dimension mappings must be unique zero-based indices")
		}
		seen[*index] = true
	}
	return nil
}

func validateMetricChartSortJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "dimension", "measureId", "direction"); err != nil {
		return err
	}
	var input struct {
		Dimension *int    `json:"dimension"`
		MeasureID *string `json:"measureId"`
		Direction string  `json:"direction"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	if (input.Dimension == nil) == (input.MeasureID == nil) || (input.Direction != "asc" && input.Direction != "desc") {
		return errors.New("chart sort needs one dimension or measure and an asc or desc direction")
	}
	if (input.Dimension != nil && (*input.Dimension < 0 || *input.Dimension >= maxPanoramaMetricDimensions)) ||
		(input.MeasureID != nil && !validIdentifier(*input.MeasureID)) {
		return errors.New("invalid chart sort target")
	}
	return nil
}

func validateMetricChartPivotJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "rowDimensions", "columnDimensions"); err != nil {
		return err
	}
	var input struct {
		Rows    json.RawMessage `json:"rowDimensions"`
		Columns json.RawMessage `json:"columnDimensions"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	if err := validateMetricChartDimensionIndices(input.Rows, 1, maxPanoramaMetricDimensions-1); err != nil {
		return err
	}
	return validateMetricChartDimensionIndices(input.Columns, 1, maxPanoramaMetricDimensions-1)
}

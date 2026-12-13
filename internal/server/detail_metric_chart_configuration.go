package server

import (
	"encoding/json"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
)

func validateDefinitionDetailMetricChartsJSON(raw json.RawMessage) error {
	var charts []json.RawMessage
	if err := json.Unmarshal(raw, &charts); err != nil || charts == nil {
		return errors.New("detailMetricCharts must be an array")
	}
	if len(charts) > configengine.MaxProjectDetailMetricCharts {
		return errors.New("a work item type supports at most 50 detail metric charts")
	}
	seen := make(map[string]struct{}, len(charts))
	for _, chart := range charts {
		if err := validateObjectProperties(chart, "key", "name", "source", "query", "display", "updateMode"); err != nil {
			return err
		}
		var input struct {
			Key        string          `json:"key"`
			Name       string          `json:"name"`
			Source     json.RawMessage `json:"source"`
			Query      json.RawMessage `json:"query"`
			Display    json.RawMessage `json:"display"`
			UpdateMode *string         `json:"updateMode"`
		}
		if err := json.Unmarshal(chart, &input); err != nil {
			return err
		}
		if !validIdentifier(input.Key) {
			return errors.New("detail metric chart requires a configuration key")
		}
		if _, duplicate := seen[input.Key]; duplicate {
			return errors.New("detail metric chart keys must be unique within the work item type")
		}
		seen[input.Key] = struct{}{}
		if err := validateDetailMetricChartSourceJSON(input.Source); err != nil {
			return err
		}
		if err := validateDetailMetricChartQueryJSON(input.Query); err != nil {
			return err
		}
		if err := viewsValidationOnlyHooks().ValidateMetricChartContents(input.Name, input.Query, input.Display, input.UpdateMode); err != nil {
			return err
		}
	}
	return nil
}

func validateDetailMetricChartSourceJSON(raw json.RawMessage) error {
	var source struct {
		Kind       string  `json:"kind"`
		TypeID     *string `json:"typeId"`
		RelationID string  `json:"relationId"`
		Direction  string  `json:"direction"`
		WorkflowID string  `json:"workflowId"`
		NodeID     string  `json:"nodeId"`
	}
	if err := json.Unmarshal(raw, &source); err != nil {
		return err
	}
	if source.TypeID != nil && !validIdentifier(*source.TypeID) {
		return errors.New("detail metric chart source requires a valid work item type")
	}
	switch source.Kind {
	case "hierarchy_children":
		return validateObjectProperties(raw, "kind", "typeId")
	case "relation":
		if validIdentifier(source.RelationID) && (source.Direction == "forward" || source.Direction == "reverse") {
			return validateObjectProperties(raw, "kind", "relationId", "direction")
		}
	case "node_subtasks":
		if validIdentifier(source.WorkflowID) && validIdentifier(source.NodeID) {
			return validateObjectProperties(raw, "kind", "workflowId", "nodeId", "typeId")
		}
	}
	return errors.New("invalid detail metric chart source")
}

func validateDetailMetricChartQueryJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "object", "search", "filter", "dimension", "dimensions", "measures"); err != nil {
		return err
	}
	var query struct {
		Object *string `json:"object"`
	}
	if err := json.Unmarshal(raw, &query); err != nil {
		return err
	}
	if query.Object != nil && *query.Object != "work_item" {
		return errors.New("detail metric chart queries measure work items")
	}
	return nil
}

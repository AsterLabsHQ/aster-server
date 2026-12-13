package automation

import (
	"encoding/json"
	"errors"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
)

func (v AuthoringValidation) collectionFilters(filters []json.RawMessage) error {
	for _, raw := range filters {
		var filter struct {
			Kind       string   `json:"kind"`
			Operator   string   `json:"operator"`
			StatusIDs  []string `json:"statusIds"`
			Categories []string `json:"categories"`
			WorkflowID *string  `json:"workflowId"`
			NodeIDs    []string `json:"nodeIds"`
			Source     string   `json:"source"`
			FromDays   *int     `json:"fromDays"`
			ToDays     *int     `json:"toDays"`
			FieldID    *string  `json:"fieldId"`
			NodeID     *string  `json:"nodeId"`
		}
		if err := json.Unmarshal(raw, &filter); err != nil {
			return err
		}
		containsOperator := filter.Operator == "in" || filter.Operator == "not_in"
		switch filter.Kind {
		case "status":
			if err := v.ValidateObjectProperties(raw, "kind", "operator", "statusIds", "workflowId"); err != nil {
				return err
			}
			if !containsOperator || !validCollectionFilterValues(filter.StatusIDs, 50, automationmodel.ValidIdentifier) ||
				(filter.WorkflowID != nil && !automationmodel.ValidIdentifier(*filter.WorkflowID)) {
				return errors.New("status filter requires an operator and distinct status identifiers")
			}
		case "status_category":
			if err := v.ValidateObjectProperties(raw, "kind", "operator", "categories"); err != nil {
				return err
			}
			category := func(value string) bool { return value == "todo" || value == "in_progress" || value == "done" }
			if !containsOperator || !validCollectionFilterValues(filter.Categories, 3, category) {
				return errors.New("status category filter requires an operator and distinct categories")
			}
		case "active_node", "workflow_node":
			if err := v.ValidateObjectProperties(raw, "kind", "workflowId", "nodeIds"); err != nil {
				return err
			}
			if filter.WorkflowID == nil || !automationmodel.ValidIdentifier(*filter.WorkflowID) || !validCollectionFilterValues(filter.NodeIDs, 50, automationmodel.ValidIdentifier) {
				return errors.New("node filter requires a workflow and distinct node identifiers")
			}
		case "date_window":
			if err := v.collectionDateWindow(raw, filter.Source, filter.FromDays, filter.ToDays, filter.FieldID, filter.WorkflowID, filter.NodeID); err != nil {
				return err
			}
		default:
			return errors.New("unknown collection filter kind")
		}
	}
	return nil
}

func (v AuthoringValidation) collectionDateWindow(raw []byte, source string, from, to *int, fieldID, workflowID, nodeID *string) error {
	if from == nil || to == nil || *from < -365 || *to > 365 || *from > *to {
		return errors.New("date window requires ordered integer bounds from -365 to 365")
	}
	properties := []string{"kind", "source", "fromDays", "toDays"}
	switch source {
	case "planned_start_date", "planned_due_date":
	case "date_field":
		if fieldID == nil || !automationmodel.ValidIdentifier(*fieldID) {
			return errors.New("date field window requires a field identifier")
		}
		properties = append(properties, "fieldId")
	case "node_completed_date", "node_planned_start_date", "node_planned_due_date":
		if workflowID == nil || nodeID == nil || !automationmodel.ValidIdentifier(*workflowID) || !automationmodel.ValidIdentifier(*nodeID) {
			return errors.New("node date window requires workflow and node identifiers")
		}
		properties = append(properties, "workflowId", "nodeId")
	default:
		return errors.New("unknown collection date window source")
	}
	return v.ValidateObjectProperties(raw, properties...)
}

func validCollectionFilterValues(values []string, max int, valid func(string) bool) bool {
	if len(values) < 1 || len(values) > max {
		return false
	}
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		if !valid(value) || seen[value] {
			return false
		}
		seen[value] = true
	}
	return true
}

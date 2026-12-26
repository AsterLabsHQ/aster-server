package server

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningapi "github.com/AsterLabsHQ/aster-server/internal/service/planning"
)

func validateDefinitionWorkPolicies(raw []byte) error {
	var definition struct {
		Types     []json.RawMessage `json:"types"`
		Workflows []struct {
			NodeFlow struct {
				Nodes []json.RawMessage `json:"nodes"`
			} `json:"nodeFlow"`
		} `json:"workflows"`
	}
	if err := json.Unmarshal(raw, &definition); err != nil {
		return err
	}
	for _, kind := range definition.Types {
		if err := validateObjectMembers(kind, false, func(name string, value json.RawMessage) error {
			if strings.EqualFold(name, "detailMetricCharts") {
				if name != "detailMetricCharts" {
					return errors.New("use the detailMetricCharts work item type property")
				}
				return validateDefinitionDetailMetricChartsJSON(value)
			}
			if strings.EqualFold(name, "baseline") {
				if name != "baseline" {
					return errors.New("use the baseline work item type property")
				}
				return planningapi.ValidateDefinitionBaselinePolicyJSON(value)
			}
			if strings.EqualFold(name, "overallSchedule") {
				if name != "overallSchedule" {
					return errors.New("invalid work item overall schedule property")
				}
				return validateOverallScheduleJSON(value)
			}
			if strings.EqualFold(name, "terminationReasons") {
				if name != "terminationReasons" {
					return errors.New("use the terminationReasons work item type property")
				}
				return validateTerminationReasonsJSON(value)
			}
			if strings.EqualFold(name, "sprint") {
				if name != "sprint" {
					return errors.New("use the sprint work item type property")
				}
				return validateSprintSettingsJSON(value)
			}
			if strings.EqualFold(name, "actionPolicy") {
				_, err := validateStrictWorkItemActionRules(value)
				return err
			}
			if !strings.EqualFold(name, "workTimeTracking") {
				return nil
			}
			if name != "workTimeTracking" {
				return errors.New("invalid work time tracking property")
			}
			return validateWorkTimeTrackingMode(value)
		}); err != nil {
			return err
		}
	}
	for _, workflow := range definition.Workflows {
		for _, node := range workflow.NodeFlow.Nodes {
			if err := validateObjectMembers(node, false, func(name string, value json.RawMessage) error {
				for _, property := range []string{"timeTrackingDisabled", "requireActualWorkTime", "trackUnscheduled"} {
					if strings.EqualFold(name, property) && (name != property || (string(value) != "true" && string(value) != "false")) {
						return errors.New("invalid workflow node planning or time tracking flag")
					}
				}
				if strings.EqualFold(name, "completionTips") {
					var tips *string
					if name != "completionTips" || json.Unmarshal(value, &tips) != nil || tips == nil {
						return errors.New("workflow node completionTips must be a string")
					}
				}
				return nil
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateStrictWorkItemActionRules(raw json.RawMessage) (bool, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return false, err
	}
	var present bool
	var siblings []string
	for name := range fields {
		if strictWorkItemActionRuleName(name) != "" {
			present = true
		} else {
			siblings = append(siblings, name)
		}
	}
	if !present {
		return false, nil
	}
	// The older project config decoder allows null for other action rules.
	return true, validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		canonical := strictWorkItemActionRuleName(name)
		if canonical == "" {
			return nil
		}
		if name != canonical {
			return errors.New("invalid work item action policy property")
		}
		return validateObjectProperties(value, "projectEditors", "creator", "assignees", "applications", "roleIds", "groupIds")
	}, siblings...)
}

func strictWorkItemActionRuleName(name string) string {
	switch strings.ToLower(name) {
	case "teamworkload":
		return "teamWorkload"
	case "delete":
		return "delete"
	case "recover":
		return "recover"
	default:
		return ""
	}
}

func validateWorkTimeTrackingMode(raw json.RawMessage) error {
	var mode string
	if err := json.Unmarshal(raw, &mode); err != nil || mode == "" {
		return errors.New("workTimeTracking must be a nonempty string")
	}
	return nil
}

func validateOverallScheduleJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "dateRangeFieldId", "estimateFieldId", "roleIds"); err != nil {
		return err
	}
	var schedule configmodel.WorkItemOverallSchedule
	if err := json.Unmarshal(raw, &schedule); err != nil {
		return err
	}
	if !validIdentifier(schedule.DateRangeFieldID) || !validIdentifier(schedule.EstimateFieldID) ||
		len(schedule.RoleIDs) < 1 || len(schedule.RoleIDs) > 80 {
		return errors.New("overallSchedule requires date range and estimate field IDs and 1 to 80 unique role IDs")
	}
	roles := make(map[string]struct{}, len(schedule.RoleIDs))
	for _, roleID := range schedule.RoleIDs {
		if _, duplicate := roles[roleID]; duplicate || !validIdentifier(roleID) {
			return errors.New("overallSchedule role IDs must be valid and distinct")
		}
		roles[roleID] = struct{}{}
	}
	return nil
}

func validateTerminationReasonsJSON(raw json.RawMessage) error {
	if string(raw) == "null" {
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return errors.New("terminationReasons must be an array")
	}
	if len(items) > 30 {
		return errors.New("terminationReasons accepts at most 30 entries")
	}
	for _, item := range items {
		if err := validateObjectProperties(item, "id", "name", "disabled"); err != nil {
			return err
		}
	}
	return nil
}

func validateSprintSettingsJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "itemRelationIds"); err != nil {
		return err
	}
	var settings configmodel.SprintSettings
	if err := json.Unmarshal(raw, &settings); err != nil {
		return errors.New("sprint must be an object with itemRelationIds")
	}
	if len(settings.ItemRelationIDs) == 0 || len(settings.ItemRelationIDs) > 10 {
		return errors.New("sprint.itemRelationIds requires 1 to 10 relation identifiers")
	}
	seen := make(map[string]struct{}, len(settings.ItemRelationIDs))
	for _, id := range settings.ItemRelationIDs {
		if _, duplicate := seen[id]; duplicate || !validIdentifier(id) {
			return errors.New("sprint.itemRelationIds must contain valid distinct relation identifiers")
		}
		seen[id] = struct{}{}
	}
	return nil
}

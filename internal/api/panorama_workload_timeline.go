package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

// View saves and timeline queries can each carry 20 sources with up to 100 node IDs per source.
const maxPanoramaWorkloadJSONBody = 1 << 19

var panoramaWorkloadPreferenceProperties = []string{
	"scope", "teamIds", "memberIds", "includeDirectSubtasks", "includeUnscheduled", "includeNodeTasks", "onlyScheduledMembers",
	"nodeFilters", "memberSort",
}

func (s service) queryPanoramaWorkloadTimeline(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.PanoramaWorkloadTimelineInput](ctx, maxPanoramaWorkloadJSONBody, validatePanoramaWorkloadTimelineJSON)
	if !ok {
		return nil
	}
	page, err := s.storage.QueryPanoramaWorkloadTimeline(ctx, actor, ctx.Vars().Get("viewId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) querySpaceWorkloadTimeline(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.PanoramaWorkloadTimelineInput](ctx, maxPanoramaWorkloadJSONBody, func(raw []byte) error {
		return validateWorkloadTimelineJSON(raw, false)
	})
	if !ok {
		return nil
	}
	page, err := s.storage.QuerySpaceWorkloadTimeline(ctx, actor, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}

func validatePanoramaWorkloadTimelineJSON(raw []byte) error {
	return validateWorkloadTimelineJSON(raw, true)
}

func validateWorkloadTimelineJSON(raw []byte, savedView bool) error {
	if !utf8.Valid(raw) {
		return errors.New("workload timeline must use valid UTF-8")
	}
	properties := append([]string{"dateRange", "search", "limit", "cursor", "useViewDefaults"}, panoramaWorkloadPreferenceProperties...)
	if err := validateObjectProperties(raw, properties...); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if err := validatePanoramaMetricDateRangeJSON(fields["dateRange"]); err != nil {
		return err
	}
	if err := validatePanoramaWorkloadPreferences(fields, false); err != nil {
		return err
	}
	var input store.PanoramaWorkloadTimelineInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	if savedView && input.UseViewDefaults {
		for _, property := range panoramaWorkloadPreferenceProperties {
			if _, supplied := fields[property]; supplied {
				return errors.New("useViewDefaults cannot be combined with explicit workload timeline preferences")
			}
		}
	}
	if utf8.RuneCountInString(strings.TrimSpace(input.Search)) > 200 || strings.ContainsRune(input.Search, 0) {
		return errors.New("workload timeline search must contain up to 200 characters")
	}
	if _, ok := fields["limit"]; ok && (input.Limit < 1 || input.Limit > 200) {
		return errors.New("workload timeline page size must be between 1 and 200")
	}
	return nil
}

func validatePanoramaWorkloadTimelineDefaultsJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, panoramaWorkloadPreferenceProperties...); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	return validatePanoramaWorkloadPreferences(fields, true)
}

func validatePanoramaWorkloadPreferences(fields map[string]json.RawMessage, saved bool) error {
	var scope string
	if value, supplied := fields["scope"]; supplied {
		if json.Unmarshal(value, &scope) != nil || (scope != "personal" && scope != "team") {
			return errors.New("workload timeline scope must be personal or team")
		}
	}
	if value, supplied := fields["teamIds"]; supplied {
		if saved && scope != "team" {
			return errors.New("saved teamIds require team scope")
		}
		if err := validatePlanningIdentifierList(value, 1, 20, canonicalPlanningUUID); err != nil {
			return err
		}
	}
	if value, supplied := fields["memberIds"]; supplied {
		if saved && scope != "team" {
			return errors.New("saved memberIds require team scope")
		}
		if err := validatePlanningIdentifierList(value, 1, 100, identifierPattern.MatchString); err != nil {
			return err
		}
	}
	if value, supplied := fields["nodeFilters"]; supplied {
		if err := validatePanoramaWorkloadNodeFiltersJSON(value); err != nil {
			return err
		}
	}
	if value, supplied := fields["memberSort"]; supplied {
		var order string
		if err := json.Unmarshal(value, &order); err != nil {
			return err
		}
		switch order {
		case "allocated_minutes_asc", "allocated_minutes_desc", "scheduled_work_items_asc", "scheduled_work_items_desc":
		default:
			return errors.New("invalid workload timeline member sort")
		}
	}
	return nil
}

func validatePanoramaWorkloadNodeFiltersJSON(raw json.RawMessage) error {
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return err
	}
	if len(entries) == 0 || len(entries) > 20 {
		return errors.New("nodeFilters must contain 1 to 20 source pairs")
	}
	seen := make(map[[2]string]bool, len(entries))
	for _, entry := range entries {
		if err := validateObjectProperties(entry, "projectId", "typeId", "nodeIds"); err != nil {
			return err
		}
		var filter struct {
			ProjectID string          `json:"projectId"`
			TypeID    string          `json:"typeId"`
			NodeIDs   json.RawMessage `json:"nodeIds"`
		}
		if err := json.Unmarshal(entry, &filter); err != nil {
			return err
		}
		key := [2]string{filter.ProjectID, filter.TypeID}
		if !validIdentifier(filter.ProjectID) || !validIdentifier(filter.TypeID) || seen[key] {
			return errors.New("nodeFilters must name distinct valid source pairs")
		}
		if err := validatePlanningIdentifierList(filter.NodeIDs, 1, 100, validIdentifier); err != nil {
			return err
		}
		seen[key] = true
	}
	return nil
}

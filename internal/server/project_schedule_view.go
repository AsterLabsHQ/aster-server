package server

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	viewsapi "github.com/AsterLabsHQ/aster-server/internal/service/views"
)

func validateProjectViewScheduleSettingsJSON(raw json.RawMessage, template bool) error {
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "columns":
			return validateScheduleViewIDs(value, 84, validIdentifier)
		case "levels":
			var levels []json.RawMessage
			if json.Unmarshal(value, &levels) != nil || len(levels) > 9 {
				return errors.New("schedule levels must be an array of at most nine overrides")
			}
			for _, level := range levels {
				if err := validateScheduleViewLevelJSON(level); err != nil {
					return err
				}
			}
		case "nodeFilter":
			return validateScheduleViewNodeFilterJSON(value, template)
		case "showTasks", "showDependencies":
			return validateScheduleViewBool(value)
		case "layout":
			if string(value) != `"table"` && string(value) != `"gantt"` && string(value) != `"calendar"` {
				return errors.New("schedule layout must be table, gantt or calendar")
			}
		case "calendar":
			return validateScheduleViewCalendarJSON(value)
		case "zoom":
			switch string(value) {
			case `"day"`, `"week"`, `"month"`, `"two_months"`, `"quarter"`, `"half_year"`, `"year"`:
			default:
				return errors.New("schedule zoom must be day, week, month, two_months, quarter, half_year or year")
			}
		case "colorBy":
			return viewsapi.ValidateViewGroupByJSON(validateObjectProperties, validIdentifier, value)
		default:
			return errors.New("unknown schedule settings property")
		}
		return nil
	})
}

func validateScheduleViewCalendarJSON(raw json.RawMessage) error {
	hasStart := false
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "startFieldId":
			hasStart = true
		case "endFieldId":
		default:
			return errors.New("unknown schedule calendar property")
		}
		var id string
		if json.Unmarshal(value, &id) != nil || !validIdentifier(id) {
			return errors.New("invalid schedule calendar field")
		}
		return nil
	})
	if err == nil && !hasStart {
		return errors.New("a schedule calendar requires startFieldId")
	}
	return err
}

func validateScheduleViewLevelJSON(raw json.RawMessage) error {
	var hasLevel, hasColumns bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "level":
			hasLevel = true
			var level int
			if json.Unmarshal(value, &level) != nil || level < 2 || level > 10 {
				return errors.New("a schedule level override must be between 2 and 10")
			}
		case "columns":
			hasColumns = true
			return validateScheduleViewIDs(value, 84, validIdentifier)
		default:
			return errors.New("unknown schedule level property")
		}
		return nil
	})
	if err == nil && (!hasLevel || !hasColumns) {
		return errors.New("a schedule level requires level and columns")
	}
	return err
}

func validateScheduleViewNodeFilterJSON(raw json.RawMessage, template bool) error {
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "scheduleRequired", "scheduled":
			return validateScheduleViewBool(value)
		case "name":
			var name string
			if !utf8.Valid(value) || json.Unmarshal(value, &name) != nil || strings.ContainsRune(name, 0) || utf8.RuneCountInString(strings.TrimSpace(name)) > 120 {
				return errors.New("invalid schedule node name")
			}
		case "statuses":
			return validateScheduleViewIDs(value, 5, func(status string) bool {
				switch status {
				case "inactive", "waiting", "active", "completed", "skipped":
					return true
				}
				return false
			})
		case "assigneeIds":
			if template {
				return errors.New("templates do not accept concrete schedule filter assignees")
			}
			return validateScheduleViewIDs(value, 100, validIdentifier)
		default:
			return errors.New("unknown schedule node filter property")
		}
		return nil
	})
}

func validateScheduleViewBool(value json.RawMessage) error {
	if string(value) != "true" && string(value) != "false" {
		return errors.New("schedule flag must be a boolean")
	}
	return nil
}

func validateScheduleViewIDs(value json.RawMessage, limit int, valid func(string) bool) error {
	var ids []string
	if json.Unmarshal(value, &ids) != nil || len(ids) > limit {
		return errors.New("invalid schedule list")
	}
	for _, id := range ids {
		if !valid(id) {
			return errors.New("invalid schedule list item")
		}
	}
	return nil
}

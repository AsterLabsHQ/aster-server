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

func (s service) queryProjectViewSchedule(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply schedule query options in the request body")
	}
	vars := ctx.Vars()
	projectID, viewID := vars.Get("projectId"), vars.Get("viewId")
	if !validIdentifier(projectID) || !validIdentifier(viewID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "supply valid projectId and viewId")
	}
	input, ok := readJSONWithValidator[store.RecordScheduleQuery](ctx, maxJSONBody, validateRecordScheduleQueryJSON)
	if !ok {
		return nil
	}
	if err := store.ValidateRecordScheduleWindow(input.StartDate, input.EndDate); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	page, err := s.storage.QueryProjectViewSchedule(ctx, actor, projectID, viewID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, recordSchedulePageResponse{
		RecordSchedulePage: page,
		Rows:               recordTreeResponse(page.RecordTreePage).Rows,
	})
}

type recordSchedulePageResponse struct {
	store.RecordSchedulePage
	Rows []recordTreeRowResponse `json:"rows"`
}

func validateRecordScheduleQueryJSON(raw []byte) error {
	return validateRecordTreeQueryOptions(raw, func(name string, value json.RawMessage) (bool, error) {
		if name != "startDate" && name != "endDate" {
			return false, nil
		}
		var date string
		if json.Unmarshal(value, &date) != nil {
			return true, errors.New("schedule dates must be strings")
		}
		return true, nil
	})
}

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
		default:
			return errors.New("unknown schedule settings property")
		}
		return nil
	})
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

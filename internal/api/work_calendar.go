package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) tenantWorkCalendar(ctx kratoshttp.Context, actor store.Principal) error {
	calendar, err := s.storage.TenantWorkCalendar(ctx, actor)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, calendar)
}

func (s service) updateTenantWorkCalendar(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.TenantWorkCalendar](ctx, maxJSONBody, validateWorkCalendarJSON)
	if !ok {
		return nil
	}
	calendar, err := s.storage.UpdateTenantWorkCalendar(ctx, actor, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, calendar)
}

func (s service) previewTenantWorkCalendar(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.WorkCalendarPreviewInput](ctx, maxJSONBody, validateWorkCalendarPreviewJSON)
	if !ok {
		return nil
	}
	preview, err := s.storage.PreviewTenantWorkCalendar(ctx, actor, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, preview)
}

func validateWorkCalendarPreviewJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "startDate", "endDate", "calendar"); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if name == "calendar" {
			return validateWorkCalendarJSON(value)
		}
		return nil
	})
}

func validateWorkCalendarJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "revision", "workingWeekdays", "holidayRegion", "rules", "standardDailyMinutes", "dailyWorkTimeLimitMinutes"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if !nonnegativeJSONRevision(fields["revision"]) {
		return errors.New("work calendar requires a nonnegative revision")
	}
	if value, ok := fields["holidayRegion"]; ok {
		var region *string
		if json.Unmarshal(value, &region) != nil || region == nil {
			return errors.New("holidayRegion must be a string")
		}
	}
	if value, ok := fields["standardDailyMinutes"]; ok {
		var minutes int
		if json.Unmarshal(value, &minutes) != nil || minutes < 1 || minutes > 1440 {
			return errors.New("standardDailyMinutes must be an integer between 1 and 1440")
		}
	}
	if value, ok := fields["dailyWorkTimeLimitMinutes"]; ok {
		var minutes int
		if json.Unmarshal(value, &minutes) != nil || minutes < 0 || minutes > 1440 {
			return errors.New("dailyWorkTimeLimitMinutes must be an integer between 0 and 1440")
		}
	}
	var weekdays []json.RawMessage
	if json.Unmarshal(fields["workingWeekdays"], &weekdays) != nil || len(weekdays) < 1 || len(weekdays) > 7 {
		return errors.New("work calendar requires one to seven weekdays")
	}
	for _, rawDay := range weekdays {
		var weekday int
		if json.Unmarshal(rawDay, &weekday) != nil || weekday < 1 || weekday > 7 {
			return errors.New("work calendar weekdays must be ISO weekday numbers")
		}
	}
	if rules, ok := fields["rules"]; ok {
		var values []json.RawMessage
		if json.Unmarshal(rules, &values) != nil || values == nil || len(values) > 100 {
			return errors.New("work calendar rules must be an array")
		}
		for _, rule := range values {
			if err := validateWorkCalendarRuleJSON(rule); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateWorkCalendarRuleJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "date", "working", "repeatEveryDays", "untilDate"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	var working *bool
	var date string
	if json.Unmarshal(fields["working"], &working) != nil || working == nil || json.Unmarshal(fields["date"], &date) != nil || date == "" {
		return errors.New("work calendar rule requires a date and a working indicator")
	}
	if value, ok := fields["repeatEveryDays"]; ok {
		var repeat int
		if json.Unmarshal(value, &repeat) != nil || repeat < 1 || repeat > 366 {
			return errors.New("work calendar repeat interval must be between 1 and 366")
		}
	}
	if value, ok := fields["untilDate"]; ok {
		var until string
		if json.Unmarshal(value, &until) != nil || until == "" || fields["repeatEveryDays"] == nil {
			return errors.New("work calendar end date requires a repeat interval")
		}
	}
	return nil
}

func nonnegativeJSONRevision(raw json.RawMessage) bool {
	var revision *int64
	return json.Unmarshal(raw, &revision) == nil && revision != nil && *revision >= 0
}

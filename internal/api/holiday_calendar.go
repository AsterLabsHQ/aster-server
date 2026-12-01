package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) listHolidayCalendars(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.ListHolidayCalendars(ctx, actor)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, map[string]any{"calendars": items})
}

func (s service) holidayCalendar(ctx kratoshttp.Context, actor store.Principal) error {
	region := ctx.Vars().Get("region")
	year, ok := parseHolidayYearParam(ctx)
	if !ok {
		return nil
	}
	calendar, err := s.storage.HolidayCalendar(ctx, actor, region, year)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, calendar)
}

func (s service) replaceHolidayCalendar(ctx kratoshttp.Context, actor store.Principal) error {
	region := ctx.Vars().Get("region")
	year, ok := parseHolidayYearParam(ctx)
	if !ok {
		return nil
	}
	input, ok := readJSONWithValidator[store.ReplaceHolidayCalendarInput](ctx, maxJSONBody, validateReplaceHolidayCalendarJSON)
	if !ok {
		return nil
	}
	calendar, err := s.storage.ReplaceHolidayCalendar(ctx, actor, region, year, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, calendar)
}

func (s service) deleteHolidayCalendar(ctx kratoshttp.Context, actor store.Principal) error {
	region := ctx.Vars().Get("region")
	year, ok := parseHolidayYearParam(ctx)
	if !ok {
		return nil
	}
	if err := s.storage.DeleteHolidayCalendar(ctx, actor, region, year); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func parseHolidayYearParam(ctx kratoshttp.Context) (int, bool) {
	raw := ctx.Vars().Get("year")
	year, err := strconv.Atoi(raw)
	if err != nil || year < 1970 || year > 2100 {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_holiday_year", "节假日年份须在 1970 至 2100 之间")
		return 0, false
	}
	return year, true
}

func validateReplaceHolidayCalendarJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "days"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	rawDays, ok := fields["days"]
	if !ok {
		return errors.New("holiday calendar requires days")
	}
	var items []json.RawMessage
	if json.Unmarshal(rawDays, &items) != nil || items == nil || len(items) > 366 {
		return errors.New("days must be an array of at most 366 entries")
	}
	for _, item := range items {
		if err := validateHolidayCalendarDayJSON(item); err != nil {
			return err
		}
	}
	return nil
}

func validateHolidayCalendarDayJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "date", "working", "name"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	var date, name *string
	var working *bool
	if json.Unmarshal(fields["date"], &date) != nil || date == nil || *date == "" ||
		json.Unmarshal(fields["working"], &working) != nil || working == nil ||
		json.Unmarshal(fields["name"], &name) != nil || name == nil || *name == "" {
		return errors.New("holiday day requires date, working, and name")
	}
	return nil
}

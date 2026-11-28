package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) listWorkTimeEntries(ctx kratoshttp.Context, actor store.Principal) error {
	values, ok := readWorkTimeQuery(ctx, "startDate", "endDate", "limit", "cursor")
	if !ok {
		return nil
	}
	paging, ok := readRecordPageValues(ctx, values, 512)
	if !ok {
		return nil
	}
	input := store.WorkTimeEntryListInput{
		StartDate: values.Get("startDate"), EndDate: values.Get("endDate"), Limit: paging.Limit, Cursor: paging.Cursor,
	}
	vars := ctx.Vars()
	page, err := s.storage.ListWorkTimeEntries(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.WorkTimeEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) myWorkTime(ctx kratoshttp.Context, actor store.Principal) error {
	values, ok := readWorkTimeQuery(ctx, "startDate", "endDate", "limit", "cursor")
	if !ok {
		return nil
	}
	if !values.Has("startDate") || !values.Has("endDate") {
		return writeError(ctx, http.StatusBadRequest, "invalid_my_work_time_range", "supply startDate and endDate")
	}
	paging, ok := readRecordPageValues(ctx, values, 512)
	if !ok {
		return nil
	}
	result, err := s.storage.MyWorkTime(ctx, actor, store.WorkTimeEntryListInput{
		StartDate: values.Get("startDate"), EndDate: values.Get("endDate"), Limit: paging.Limit, Cursor: paging.Cursor,
	})
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if result.Days == nil {
		result.Days = []store.MyWorkTimeDay{}
	}
	if result.Items == nil {
		result.Items = []store.MyWorkTimeEntry{}
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) workTimeSummary(ctx kratoshttp.Context, actor store.Principal) error {
	values, ok := readWorkTimeQuery(ctx, "nodeId", "startDate", "endDate", "groupBy")
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	summary, err := s.storage.WorkTimeSummary(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), store.WorkTimeSummaryInput{
		NodeID: values.Get("nodeId"), StartDate: values.Get("startDate"), EndDate: values.Get("endDate"), GroupBy: values.Get("groupBy"),
	})
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if summary.Groups == nil {
		summary.Groups = []store.WorkTimeSummaryGroup{}
	}
	return ctx.JSON(http.StatusOK, summary)
}

func readWorkTimeQuery(ctx kratoshttp.Context, accepted ...string) (url.Values, bool) {
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid work time query parameters")
		return nil, false
	}
	for name, entries := range values {
		if !slices.Contains(accepted, name) || len(entries) != 1 || entries[0] == "" {
			_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "supply supported work time query parameters exactly once")
			return nil, false
		}
	}
	return values, true
}

func (s service) createWorkTimeEntry(ctx kratoshttp.Context, actor store.Principal) error {
	key, ok := readIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	if key == "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_idempotency_key", "supply an Idempotency-Key header")
	}
	input, ok := readJSONWithValidator[store.CreateWorkTimeEntryInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateWorkTimeEntryJSON(raw, false)
	})
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	entry, err := s.storage.CreateWorkTimeEntry(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input, key)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, entry)
}

func (s service) updateWorkTimeEntry(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.UpdateWorkTimeEntryInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateWorkTimeEntryJSON(raw, true)
	})
	if !ok {
		return nil
	}
	if input.Revision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current work time entry revision")
	}
	vars := ctx.Vars()
	entry, err := s.storage.UpdateWorkTimeEntry(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("entryId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (s service) voidWorkTimeEntry(ctx kratoshttp.Context, actor store.Principal) error {
	query, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil || len(query) != 1 || len(query["revision"]) != 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply one current work time entry revision")
	}
	revision, err := strconv.ParseInt(query.Get("revision"), 10, 64)
	if err != nil || revision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive work time entry revision")
	}
	vars := ctx.Vars()
	entry, err := s.storage.VoidWorkTimeEntry(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("entryId"), revision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func validateWorkTimeEntryJSON(raw []byte, update bool) error {
	var workDate, minutes bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "workDate":
			workDate = true
			return nil
		case "minutes":
			minutes = true
			return nil
		case "description":
			return nil
		case "revision":
			if update {
				return nil
			}
		case "nodeId":
			if !update {
				var id string
				if json.Unmarshal(value, &id) == nil && validIdentifier(id) {
					return nil
				}
				return errors.New("nodeId must be an identifier")
			}
		}
		return errors.New("unknown work time entry property")
	})
	if err != nil {
		return err
	}
	if !workDate || !minutes {
		return errors.New("workDate and minutes are required")
	}
	return nil
}

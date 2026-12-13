package planning

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// MyWorkTimeRoute returns the personal work-time overview HTTP route declaration and handler.
func (h *Handler) MyWorkTimeRoute() Route {
	return Route{
		Entry:   routeauth.HTTPEntry{Method: http.MethodGet, Path: "/open/v1/my-work/time-entries", Credentials: authz.MemberCredentials},
		Handler: h.myWorkTime,
	}
}

// WorkTimeEntryRoutes returns the work-item work-time HTTP route declarations
// and handlers in router registration order.
func (h *Handler) WorkTimeEntryRoutes() []Route {
	return []Route{
		{
			Entry:   routeauth.HTTPEntry{Method: http.MethodGet, Path: "/open/v1/projects/{projectId}/records/{recordId}/time-entries", Credentials: authz.MemberCredentials},
			Handler: h.listWorkTimeEntries,
		},
		{
			Entry:   routeauth.HTTPEntry{Method: http.MethodGet, Path: "/open/v1/projects/{projectId}/records/{recordId}/time-entries/summary", Credentials: authz.MemberCredentials},
			Handler: h.workTimeSummary,
		},
		{
			Entry:   routeauth.HTTPEntry{Method: http.MethodPost, Path: "/open/v1/projects/{projectId}/records/{recordId}/time-entries", Credentials: authz.MemberCredentials},
			Handler: h.createWorkTimeEntry,
		},
		{
			Entry:   routeauth.HTTPEntry{Method: http.MethodPut, Path: "/open/v1/projects/{projectId}/records/{recordId}/time-entries/{entryId}", Credentials: authz.MemberCredentials},
			Handler: h.updateWorkTimeEntry,
		},
		{
			Entry:   routeauth.HTTPEntry{Method: http.MethodDelete, Path: "/open/v1/projects/{projectId}/records/{recordId}/time-entries/{entryId}", Credentials: authz.MemberCredentials},
			Handler: h.voidWorkTimeEntry,
		},
	}
}

func (h *Handler) listWorkTimeEntries(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	values, ok := h.readWorkTimeQuery(ctx, "startDate", "endDate", "limit", "cursor")
	if !ok {
		return nil
	}
	limit, cursor, ok := h.readPageValues(ctx, values, 512)
	if !ok {
		return nil
	}
	if h.workTime == nil {
		return h.handleError(ctx, requestID, errors.New("work time service not configured"))
	}
	vars := ctx.Vars()
	page, err := h.workTime.ListWorkTimeEntries(ctx, subject, vars.Get("projectId"), vars.Get("recordId"), planningbiz.WorkTimeEntryListInput{
		StartDate: values.Get("startDate"),
		EndDate:   values.Get("endDate"),
		Limit:     limit,
		Cursor:    cursor,
	})
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	if page.Items == nil {
		page.Items = []planningbiz.WorkTimeEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) myWorkTime(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	values, ok := h.readWorkTimeQuery(ctx, "startDate", "endDate", "limit", "cursor")
	if !ok {
		return nil
	}
	if !values.Has("startDate") || !values.Has("endDate") {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_my_work_time_range", "supply startDate and endDate", nil)
	}
	limit, cursor, ok := h.readPageValues(ctx, values, 512)
	if !ok {
		return nil
	}
	if h.workTime == nil {
		return h.handleError(ctx, requestID, errors.New("work time service not configured"))
	}
	result, err := h.workTime.MyWorkTime(ctx, subject, planningbiz.WorkTimeEntryListInput{
		StartDate: values.Get("startDate"),
		EndDate:   values.Get("endDate"),
		Limit:     limit,
		Cursor:    cursor,
	})
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	if result.Days == nil {
		result.Days = []planningbiz.MyWorkTimeDay{}
	}
	if result.Items == nil {
		result.Items = []planningbiz.MyWorkTimeEntry{}
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) workTimeSummary(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	values, ok := h.readWorkTimeQuery(ctx, "nodeId", "startDate", "endDate", "groupBy")
	if !ok {
		return nil
	}
	if h.workTime == nil {
		return h.handleError(ctx, requestID, errors.New("work time service not configured"))
	}
	vars := ctx.Vars()
	summary, err := h.workTime.WorkTimeSummary(ctx, subject, vars.Get("projectId"), vars.Get("recordId"), planningbiz.WorkTimeSummaryInput{
		NodeID:    values.Get("nodeId"),
		StartDate: values.Get("startDate"),
		EndDate:   values.Get("endDate"),
		GroupBy:   values.Get("groupBy"),
	})
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	if summary.Groups == nil {
		summary.Groups = []planningbiz.WorkTimeSummaryGroup{}
	}
	return ctx.JSON(http.StatusOK, summary)
}

func (h *Handler) createWorkTimeEntry(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	key, ok := h.readIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	if key == "" {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_idempotency_key", "supply an Idempotency-Key header", nil)
	}
	var input planningbiz.CreateWorkTimeEntryInput
	if !h.readJSONWithValidator(ctx, maxPlanningJSONBody, func(raw []byte) error {
		return validateWorkTimeEntryJSON(raw, false)
	}, &input) {
		return nil
	}
	if h.workTime == nil {
		return h.handleError(ctx, requestID, errors.New("work time service not configured"))
	}
	vars := ctx.Vars()
	entry, err := h.workTime.CreateWorkTimeEntry(ctx, subject, requestID, vars.Get("projectId"), vars.Get("recordId"), input, key)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusCreated, entry)
}

func (h *Handler) updateWorkTimeEntry(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	var input planningbiz.UpdateWorkTimeEntryInput
	if !h.readJSONWithValidator(ctx, maxPlanningJSONBody, func(raw []byte) error {
		return validateWorkTimeEntryJSON(raw, true)
	}, &input) {
		return nil
	}
	if input.Revision < 1 {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current work time entry revision", nil)
	}
	if h.workTime == nil {
		return h.handleError(ctx, requestID, errors.New("work time service not configured"))
	}
	vars := ctx.Vars()
	entry, err := h.workTime.UpdateWorkTimeEntry(ctx, subject, requestID, vars.Get("projectId"), vars.Get("recordId"), vars.Get("entryId"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (h *Handler) voidWorkTimeEntry(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	query, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil || len(query) != 1 || len(query["revision"]) != 1 {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply one current work time entry revision", nil)
	}
	revision, err := strconv.ParseInt(query.Get("revision"), 10, 64)
	if err != nil || revision < 1 {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive work time entry revision", nil)
	}
	if h.workTime == nil {
		return h.handleError(ctx, requestID, errors.New("work time service not configured"))
	}
	vars := ctx.Vars()
	entry, err := h.workTime.VoidWorkTimeEntry(ctx, subject, requestID, vars.Get("projectId"), vars.Get("recordId"), vars.Get("entryId"), revision)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (h *Handler) readWorkTimeQuery(ctx kratoshttp.Context, accepted ...string) (url.Values, bool) {
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		_ = h.writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid work time query parameters", nil)
		return nil, false
	}
	for name, entries := range values {
		if !slices.Contains(accepted, name) || len(entries) != 1 || entries[0] == "" {
			_ = h.writeError(ctx, http.StatusBadRequest, "invalid_query", "supply supported work time query parameters exactly once", nil)
			return nil, false
		}
	}
	return values, true
}

func (h *Handler) readPageValues(ctx kratoshttp.Context, values url.Values, cursorLimit int) (int, string, bool) {
	limit := 50
	cursor := values.Get("cursor")
	if len(values["limit"]) > 1 || len(values["cursor"]) > 1 || len(cursor) > cursorLimit {
		_ = h.writeError(ctx, http.StatusBadRequest, "invalid_query", "supply a single limit and cursor", nil)
		return 0, "", false
	}
	if values.Has("limit") {
		parsed, err := strconv.Atoi(values.Get("limit"))
		if err != nil || parsed < 1 || parsed > 100 {
			_ = h.writeError(ctx, http.StatusBadRequest, "invalid_limit", "limit must be between 1 and 100", nil)
			return 0, "", false
		}
		limit = parsed
	}
	return limit, cursor, true
}

func (h *Handler) readIdempotencyKey(ctx kratoshttp.Context) (string, bool) {
	keys := ctx.Header().Values("Idempotency-Key")
	if len(keys) == 0 {
		return "", true
	}
	if len(keys) != 1 || !planningIdentifierPattern.MatchString(keys[0]) {
		_ = h.writeError(ctx, http.StatusBadRequest, "invalid_idempotency_key",
			"supply one idempotency key of up to 128 letters, digits, dots, underscores or hyphens", nil)
		return "", false
	}
	return keys[0], true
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
				if json.Unmarshal(value, &id) == nil && planningIdentifierPattern.MatchString(id) {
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

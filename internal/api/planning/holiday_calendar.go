// Package planning implements the narrow HTTP adapter for the planning
// bounded context's regional holiday calendar endpoints.
package planning

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/authz"
	domainplanning "ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/platform/errs"
)

const maxHolidayCalendarJSONBody = 1 << 16

// HolidayCalendarStore is the narrow domain interface required by the planning
// holiday calendar HTTP handlers.
type HolidayCalendarStore interface {
	ListHolidayCalendars(ctx context.Context, subject authz.Subject) ([]domainplanning.HolidayCalendarSummary, error)
	HolidayCalendar(ctx context.Context, subject authz.Subject, region string, year int) (domainplanning.HolidayCalendar, error)
	ReplaceHolidayCalendar(ctx context.Context, subject authz.Subject, region string, year int, input domainplanning.ReplaceHolidayCalendarInput) (domainplanning.HolidayCalendar, error)
	DeleteHolidayCalendar(ctx context.Context, subject authz.Subject, region string, year int) error
}

// Route pairs one authorization boundary entry with its authenticated handler.
type Route struct {
	Entry   authz.HTTPEntry
	Handler func(ctx kratoshttp.Context, subject authz.Subject, requestID string) error
}

// Option configures optional observability hooks on Handler.
type Option func(*Handler)

// WithErrorCodeObserver records the error code on the active access log entry.
func WithErrorCodeObserver(observe func(context.Context, string)) Option {
	return func(h *Handler) { h.observeErrorCode = observe }
}

// WithFailureLogger logs masked internal errors on the active request context.
func WithFailureLogger(logFn func(context.Context, string, string, error)) Option {
	return func(h *Handler) { h.logFailure = logFn }
}

// Handler serves the regional holiday calendar HTTP routes.
type Handler struct {
	calendars        HolidayCalendarStore
	observeErrorCode func(context.Context, string)
	logFailure       func(context.Context, string, string, error)
}

// NewHandler creates a planning holiday calendar HTTP handler.
func NewHandler(calendars HolidayCalendarStore, opts ...Option) *Handler {
	h := &Handler{calendars: calendars}
	for _, opt := range opts {
		if opt != nil {
			opt(h)
		}
	}
	return h
}

// Routes returns the holiday calendar HTTP route declarations and handlers in
// deterministic order for mounting into the API composition root.
func (h *Handler) Routes() []Route {
	return []Route{
		{
			Entry:   authz.HTTPEntry{Method: http.MethodGet, Path: "/open/v1/holiday-calendars", Credentials: authz.MemberCredentials},
			Handler: h.listHolidayCalendars,
		},
		{
			Entry:   authz.HTTPEntry{Method: http.MethodGet, Path: "/open/v1/holiday-calendars/{region}/{year}", Credentials: authz.MemberCredentials},
			Handler: h.holidayCalendar,
		},
		{
			Entry:   authz.HTTPEntry{Method: http.MethodPut, Path: "/open/v1/holiday-calendars/{region}/{year}", Credentials: authz.MemberCredentials},
			Handler: h.replaceHolidayCalendar,
		},
		{
			Entry:   authz.HTTPEntry{Method: http.MethodDelete, Path: "/open/v1/holiday-calendars/{region}/{year}", Credentials: authz.MemberCredentials},
			Handler: h.deleteHolidayCalendar,
		},
	}
}

func (h *Handler) listHolidayCalendars(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	if h.calendars == nil {
		return h.handleError(ctx, requestID, errors.New("holiday calendar service not configured"))
	}
	items, err := h.calendars.ListHolidayCalendars(ctx, subject)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, map[string]any{"calendars": items})
}

func (h *Handler) holidayCalendar(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	region := ctx.Vars().Get("region")
	year, ok := h.parseHolidayYearParam(ctx)
	if !ok {
		return nil
	}
	if h.calendars == nil {
		return h.handleError(ctx, requestID, errors.New("holiday calendar service not configured"))
	}
	calendar, err := h.calendars.HolidayCalendar(ctx, subject, region, year)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, calendar)
}

func (h *Handler) replaceHolidayCalendar(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	region := ctx.Vars().Get("region")
	year, ok := h.parseHolidayYearParam(ctx)
	if !ok {
		return nil
	}
	input, ok := h.readReplaceHolidayCalendarJSON(ctx)
	if !ok {
		return nil
	}
	if h.calendars == nil {
		return h.handleError(ctx, requestID, errors.New("holiday calendar service not configured"))
	}
	calendar, err := h.calendars.ReplaceHolidayCalendar(ctx, subject, region, year, input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, calendar)
}

func (h *Handler) deleteHolidayCalendar(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	region := ctx.Vars().Get("region")
	year, ok := h.parseHolidayYearParam(ctx)
	if !ok {
		return nil
	}
	if h.calendars == nil {
		return h.handleError(ctx, requestID, errors.New("holiday calendar service not configured"))
	}
	if err := h.calendars.DeleteHolidayCalendar(ctx, subject, region, year); err != nil {
		return h.handleError(ctx, requestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) parseHolidayYearParam(ctx kratoshttp.Context) (int, bool) {
	raw := ctx.Vars().Get("year")
	year, err := strconv.Atoi(raw)
	if err != nil || year < 1970 || year > 2100 {
		_ = h.writeError(ctx, http.StatusBadRequest, errs.CodeInvalidHolidayYear, "节假日年份须在 1970 至 2100 之间", nil)
		return 0, false
	}
	return year, true
}

func (h *Handler) readReplaceHolidayCalendarJSON(ctx kratoshttp.Context) (domainplanning.ReplaceHolidayCalendarInput, bool) {
	var zero domainplanning.ReplaceHolidayCalendarInput
	contentType, _, err := mime.ParseMediaType(ctx.Request().Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		_ = h.writeError(ctx, http.StatusUnsupportedMediaType, errs.CodeUnsupportedMediaType, "send an application/json body", nil)
		return zero, false
	}
	response := ctx.Response()
	if unwrapper, ok := response.(interface{ Unwrap() http.ResponseWriter }); ok {
		response = unwrapper.Unwrap()
	}
	reader := http.MaxBytesReader(response, ctx.Request().Body, maxHolidayCalendarJSONBody)
	defer reader.Close()

	decoder := json.NewDecoder(reader)
	var raw json.RawMessage
	if err := decoder.Decode(&raw); err != nil {
		h.writeJSONError(ctx, err)
		return zero, false
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		h.writeJSONError(ctx, err)
		return zero, false
	}
	if err := validateReplaceHolidayCalendarJSON(raw); err != nil {
		h.writeJSONError(ctx, err)
		return zero, false
	}
	typed := json.NewDecoder(bytes.NewReader(raw))
	typed.DisallowUnknownFields()
	typed.UseNumber()
	var input domainplanning.ReplaceHolidayCalendarInput
	if err := typed.Decode(&input); err != nil {
		h.writeJSONError(ctx, err)
		return zero, false
	}
	return input, true
}

func (h *Handler) writeJSONError(ctx kratoshttp.Context, err error) {
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		_ = h.writeError(ctx, http.StatusRequestEntityTooLarge, errs.CodeBodyTooLarge, "the request body exceeds this operation's limit", nil)
		return
	}
	_ = h.writeError(ctx, http.StatusBadRequest, errs.CodeInvalidJSON, "expected one JSON object matching the operation schema", nil)
}

func (h *Handler) handleError(ctx kratoshttp.Context, requestID string, err error) error {
	mapped := errs.MapHTTP(err)
	if mapped.WWWAuthenticate != "" {
		ctx.Response().Header().Set("WWW-Authenticate", mapped.WWWAuthenticate)
	}
	if mapped.Internal && h.logFailure != nil {
		h.logFailure(ctx, "API request failed", requestID, err)
	}
	return h.writeError(ctx, mapped.Status, mapped.Code, mapped.Message, mapped.Details)
}

func (h *Handler) writeError(ctx kratoshttp.Context, status int, code, message string, details any) error {
	if h.observeErrorCode != nil {
		h.observeErrorCode(ctx, code)
	}
	return ctx.JSON(status, errs.ResponseBody{
		Code:      code,
		Message:   message,
		RequestID: ctx.Response().Header().Get("X-Request-ID"),
		Details:   details,
	})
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

func validateObjectProperties(raw []byte, properties ...string) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return errors.New("expected an object")
	}
	seen := make(map[string]struct{})
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		field, ok := token.(string)
		if !ok {
			return errors.New("expected an object field")
		}
		folded := strings.ToLower(field)
		if _, dup := seen[folded]; dup {
			return errors.New("duplicate object field")
		}
		seen[folded] = struct{}{}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		if bytes.Equal(value, []byte("null")) {
			return errors.New("explicit null field")
		}
		if !slices.Contains(properties, field) {
			return errors.New("unknown object property")
		}
	}
	return nil
}

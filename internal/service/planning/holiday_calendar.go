// Package planning implements the narrow HTTP adapter for the planning
// bounded context (regional holiday calendars, tenant work calendars, planning
// teams, and work-time entries).
package planning

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	planningpb "github.com/AsterLabsHQ/aster-proto/business/planning/v1"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	"github.com/AsterLabsHQ/aster-server/internal/service/httperr"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

const (
	maxPlanningJSONBody        = 1 << 16
	maxHolidayCalendarJSONBody = 1 << 16
	maxRecordValueJSONBody     = 1 << 18
	maxPlanningTeamJSONBody    = 1 << 19
	maxConfigPlanningJSONBody  = 1 << 20
	maxPlanningTeamRosterIDs   = 1000
	scopeWorkItemsRead         = "work_items:read"
	scopeWorkItemsWrite        = "work_items:write"
)

var planningIdentifierPattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)

// Route pairs one authorization boundary entry with its authenticated handler.
type Route struct {
	Entry   routeauth.HTTPEntry
	Handler func(ctx kratoshttp.Context, subject authz.Subject, requestID string) error
}

// ActorRoute pairs one authorization boundary entry with an actor-scoped
// handler that may receive member or installation bearer proofs.
type ActorRoute struct {
	Entry   routeauth.HTTPEntry
	Handler func(ctx kratoshttp.Context, actor planningmodel.Actor) error
}

// Option configures dependencies and optional observability hooks on Handler.
type Option func(*Handler)

// WithWorkCalendars configures the tenant work calendar store on Handler.
func WithWorkCalendars(store planningbiz.WorkCalendarRepo) Option {
	return func(h *Handler) {
		if store != nil {
			h.workCalendars = store
		}
	}
}

// WithPlanningTeams configures the planning team store on Handler.
func WithPlanningTeams(store planningbiz.PlanningTeamRepo) Option {
	return func(h *Handler) {
		if store != nil {
			h.planningTeams = store
		}
	}
}

// WithWorkTime configures the work-time store on Handler.
func WithWorkTime(store planningbiz.WorkTimeRepo) Option {
	return func(h *Handler) {
		if store != nil {
			h.workTime = store
		}
	}
}

// WithDateRuleBindings configures the cross-project date-rule bindings store on Handler.
func WithDateRuleBindings(store planningbiz.DateRuleBindingsRepo) Option {
	return func(h *Handler) {
		if store != nil {
			h.dateRuleBindings = store
		}
	}
}

// WithPersonalPlan configures the work-item node personal plan store on Handler.
func WithPersonalPlan(store planningbiz.PersonalPlanRepo) Option {
	return func(h *Handler) {
		if store != nil {
			h.personalPlan = store
		}
	}
}

// WithTaskTemplates configures the task templates store on Handler.
func WithTaskTemplates(store planningbiz.TaskTemplatesRepo) Option {
	return func(h *Handler) {
		if store != nil {
			h.taskTemplates = store
		}
	}
}

// WithNodeTasks configures the node tasks store on Handler.
func WithNodeTasks(store planningbiz.NodeTasksRepo) Option {
	return func(h *Handler) {
		if store != nil {
			h.nodeTasks = store
		}
	}
}

// WithRecordPlan configures the record plan store on Handler.
func WithRecordPlan(store planningbiz.RecordPlanRepo) Option {
	return func(h *Handler) {
		if store != nil {
			h.recordPlan = store
		}
	}
}

// WithPlanBaselines configures the plan baselines store on Handler.
func WithPlanBaselines(store planningbiz.PlanBaselinesRepo) Option {
	return func(h *Handler) {
		if store != nil {
			h.planBaselines = store
		}
	}
}

// WithRecordPlanDraft configures the shared plan draft store on Handler.
func WithRecordPlanDraft(store planningbiz.RecordPlanDraftOperations) Option {
	return func(h *Handler) {
		if store != nil {
			h.planDraft = store
		}
	}
}

// WithCrossProjectPlan configures the cross-project plan store on Handler.
func WithCrossProjectPlan(store planningbiz.CrossProjectPlanRepo) Option {
	return func(h *Handler) {
		if store != nil {
			h.crossProjectPlan = store
		}
	}
}

// WithRecordPlanSchedule configures the smart schedule store on Handler.
func WithRecordPlanSchedule(store planningbiz.RecordPlanScheduleOperations) Option {
	return func(h *Handler) {
		if store != nil {
			h.planSchedule = store
		}
	}
}

// WithService configures all planning sub-stores backed by svc unless already set.
func WithService(svc planningbiz.Operations) Option {
	return func(h *Handler) {
		if svc == nil {
			return
		}
		if h.calendars == nil {
			h.calendars = svc
		}
		if h.workCalendars == nil {
			h.workCalendars = svc
		}
		if h.planningTeams == nil {
			h.planningTeams = svc
		}
		if h.workTime == nil {
			h.workTime = svc
		}
		if h.dateRuleBindings == nil {
			h.dateRuleBindings = svc
		}
		if h.personalPlan == nil {
			h.personalPlan = svc
		}
		if h.taskTemplates == nil {
			h.taskTemplates = svc
		}
		if h.nodeTasks == nil {
			h.nodeTasks = svc
		}
		if h.recordPlan == nil {
			h.recordPlan = svc
		}
		if h.planBaselines == nil {
			h.planBaselines = svc
		}
		if h.planDraft == nil {
			h.planDraft = svc
		}
		if h.crossProjectPlan == nil {
			h.crossProjectPlan = svc
		}
		if h.planSchedule == nil {
			h.planSchedule = svc
		}
	}
}

// WithErrorCodeObserver records the error code on the active access log entry.
func WithErrorCodeObserver(observe func(context.Context, string)) Option {
	return func(h *Handler) { h.observeErrorCode = observe }
}

// WithFailureLogger logs masked internal errors on the active request context.
func WithFailureLogger(logFn func(context.Context, string, string, error)) Option {
	return func(h *Handler) { h.logFailure = logFn }
}

// Handler serves the planning bounded-context HTTP routes.
type Handler struct {
	calendars        planningbiz.HolidayCalendarRepo
	workCalendars    planningbiz.WorkCalendarRepo
	planningTeams    planningbiz.PlanningTeamRepo
	workTime         planningbiz.WorkTimeRepo
	dateRuleBindings planningbiz.DateRuleBindingsRepo
	personalPlan     planningbiz.PersonalPlanRepo
	taskTemplates    planningbiz.TaskTemplatesRepo
	nodeTasks        planningbiz.NodeTasksRepo
	recordPlan       planningbiz.RecordPlanRepo
	planBaselines    planningbiz.PlanBaselinesRepo
	planDraft        planningbiz.RecordPlanDraftOperations
	crossProjectPlan planningbiz.CrossProjectPlanRepo
	planSchedule     planningbiz.RecordPlanScheduleOperations
	observeErrorCode func(context.Context, string)
	logFailure       func(context.Context, string, string, error)
}

// NewHandler creates a planning HTTP handler.
func NewHandler(calendars planningbiz.HolidayCalendarRepo, opts ...Option) *Handler {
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
			Entry:   routeauth.HTTPEntry{Binding: routeauth.HTTP(planningpb.OperationCalendarsAPIListHolidayCalendars), Credentials: authz.MemberCredentials},
			Handler: h.listHolidayCalendars,
		},
		{
			Entry:   routeauth.HTTPEntry{Binding: routeauth.HTTP(planningpb.OperationCalendarsAPIGetHolidayCalendar), Credentials: authz.MemberCredentials},
			Handler: h.holidayCalendar,
		},
	}
}

type AccountRoute struct {
	Entry   routeauth.HTTPEntry
	Handler func(kratoshttp.Context, string, string) error
}

func (h *Handler) AccountRoutes() []AccountRoute {
	return []AccountRoute{
		{
			Entry:   routeauth.HTTPEntry{Binding: routeauth.HTTP(planningpb.OperationCalendarsAPIReplaceHolidayCalendar), Credentials: authz.CredentialAccountSession},
			Handler: h.replaceHolidayCalendar,
		},
		{
			Entry:   routeauth.HTTPEntry{Binding: routeauth.HTTP(planningpb.OperationCalendarsAPIDeleteHolidayCalendar), Credentials: authz.CredentialAccountSession},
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

func (h *Handler) replaceHolidayCalendar(ctx kratoshttp.Context, requestID, raw string) error {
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
	calendar, err := h.calendars.ReplaceHolidayCalendar(ctx, planningbiz.NewCalendarSession(raw), region, year, input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, calendar)
}

func (h *Handler) deleteHolidayCalendar(ctx kratoshttp.Context, requestID, raw string) error {
	region := ctx.Vars().Get("region")
	year, ok := h.parseHolidayYearParam(ctx)
	if !ok {
		return nil
	}
	if h.calendars == nil {
		return h.handleError(ctx, requestID, errors.New("holiday calendar service not configured"))
	}
	if err := h.calendars.DeleteHolidayCalendar(ctx, planningbiz.NewCalendarSession(raw), region, year); err != nil {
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

func (h *Handler) readReplaceHolidayCalendarJSON(ctx kratoshttp.Context) (planningbiz.ReplaceHolidayCalendarInput, bool) {
	var input planningbiz.ReplaceHolidayCalendarInput
	if !h.readJSONWithValidator(ctx, maxHolidayCalendarJSONBody, validateReplaceHolidayCalendarJSON, &input) {
		return planningbiz.ReplaceHolidayCalendarInput{}, false
	}
	return input, true
}

func (h *Handler) readJSONWithValidator(ctx kratoshttp.Context, sizeLimit int64, validate func([]byte) error, target any) bool {
	contentType, _, err := mime.ParseMediaType(ctx.Request().Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		_ = h.writeError(ctx, http.StatusUnsupportedMediaType, errs.CodeUnsupportedMediaType, "send an application/json body", nil)
		return false
	}
	response := ctx.Response()
	if unwrapper, ok := response.(interface{ Unwrap() http.ResponseWriter }); ok {
		response = unwrapper.Unwrap()
	}
	reader := http.MaxBytesReader(response, ctx.Request().Body, sizeLimit)
	defer reader.Close()

	decoder := json.NewDecoder(reader)
	var raw json.RawMessage
	if err := decoder.Decode(&raw); err != nil {
		h.writeJSONError(ctx, err)
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		h.writeJSONError(ctx, err)
		return false
	}
	if err := validate(raw); err != nil {
		h.writeJSONError(ctx, err)
		return false
	}
	if err := routeauth.DecodeJSON(ctx, raw, target); err != nil {
		h.writeJSONError(ctx, err)
		return false
	}
	return true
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
	mapped := httperr.MapHTTP(err)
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
	return ctx.JSON(status, httperr.ResponseBody{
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

func validateObjectMembers(raw []byte, foldNames bool, visit func(string, json.RawMessage) error, nullableFields ...string) error {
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
		name := field
		if foldNames {
			name = strings.ToLower(field)
		}
		if _, dup := seen[name]; dup {
			return errors.New("duplicate object field")
		}
		seen[name] = struct{}{}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		if bytes.Equal(value, []byte("null")) && !slices.Contains(nullableFields, name) {
			return errors.New("explicit null field")
		}
		if visit != nil {
			if err := visit(name, value); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateObjectProperties(raw []byte, properties ...string) error {
	if err := validateObjectMembers(raw, true, nil); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for key := range fields {
		if !slices.Contains(properties, key) {
			return errors.New("unknown object property")
		}
	}
	return nil
}

func validIdentifier(value string) bool {
	return planningIdentifierPattern.MatchString(value)
}

func validIdentifiers(values []string) bool {
	for _, value := range values {
		if !validIdentifier(value) {
			return false
		}
	}
	return true
}

func validRoleAssignments(assignments map[string][]string) bool {
	for roleID, members := range assignments {
		if !validIdentifier(roleID) || members == nil || !validIdentifiers(members) {
			return false
		}
	}
	return true
}

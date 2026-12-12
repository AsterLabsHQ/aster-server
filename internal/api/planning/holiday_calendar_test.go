package planning

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	domainplanning "ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
)

type stubHolidayCalendarStore struct {
	list     []domainplanning.HolidayCalendarSummary
	calendar domainplanning.HolidayCalendar
	replaced domainplanning.ReplaceHolidayCalendarInput
	deleted  bool
	err      error
}

func (s *stubHolidayCalendarStore) ListHolidayCalendars(context.Context, authz.Subject) ([]domainplanning.HolidayCalendarSummary, error) {
	return s.list, s.err
}

func (s *stubHolidayCalendarStore) HolidayCalendar(context.Context, authz.Subject, string, int) (domainplanning.HolidayCalendar, error) {
	return s.calendar, s.err
}

func (s *stubHolidayCalendarStore) ReplaceHolidayCalendar(_ context.Context, _ domainplanning.HolidayCalendarAuthority, region string, year int, input domainplanning.ReplaceHolidayCalendarInput) (domainplanning.HolidayCalendar, error) {
	if s.err != nil {
		return domainplanning.HolidayCalendar{}, s.err
	}
	s.replaced = input
	s.calendar = domainplanning.HolidayCalendar{
		Region:    region,
		Year:      year,
		Revision:  1,
		UpdatedAt: time.Unix(1700000000, 0).UTC(),
		Days:      input.Days,
	}
	return s.calendar, nil
}

func (s *stubHolidayCalendarStore) DeleteHolidayCalendar(context.Context, domainplanning.HolidayCalendarAuthority, string, int) error {
	if s.err != nil {
		return s.err
	}
	s.deleted = true
	return nil
}

func newTestServer(t *testing.T, store HolidayCalendarStore, opts ...Option) *kratoshttp.Server {
	t.Helper()
	member, err := authz.NewMemberSubject("tenant-a", "member-a")
	if err != nil {
		t.Fatal(err)
	}
	srv := kratoshttp.NewServer()
	root := srv.Route("/")
	handler := NewHandler(store, opts...)
	for _, route := range handler.Routes() {
		r := route
		root.Handle(r.Entry.Method, r.Entry.Path, func(ctx kratoshttp.Context) error {
			ctx.Response().Header().Set("X-Request-ID", "0123456789abcdef0123456789abcdef")
			return r.Handler(ctx, member, "0123456789abcdef0123456789abcdef")
		})
	}
	for _, route := range handler.AccountRoutes() {
		root.Handle(route.Entry.Method, route.Entry.Path, func(ctx kratoshttp.Context) error {
			ctx.Response().Header().Set("X-Request-ID", "0123456789abcdef0123456789abcdef")
			return route.Handler(ctx, "0123456789abcdef0123456789abcdef", "fixture-account")
		})
	}
	return srv
}

func TestPlanningHolidayCalendarAdapterRoutesValidationAndErrors(t *testing.T) {
	stub := &stubHolidayCalendarStore{
		list: []domainplanning.HolidayCalendarSummary{
			{Region: "CN", Year: 2026, Revision: 1, DayCount: 1, UpdatedAt: time.Unix(1700000000, 0).UTC()},
		},
		calendar: domainplanning.HolidayCalendar{
			Region:    "CN",
			Year:      2026,
			Revision:  1,
			UpdatedAt: time.Unix(1700000000, 0).UTC(),
			Days:      []domainplanning.HolidayCalendarDay{{Date: "2026-10-01", Working: false, Name: "国庆节"}},
		},
	}
	var observedCodes []string
	var loggedInternal bool
	srv := newTestServer(t, stub,
		WithErrorCodeObserver(func(_ context.Context, code string) { observedCodes = append(observedCodes, code) }),
		WithFailureLogger(func(context.Context, string, string, error) { loggedInternal = true }),
	)

	// List & get
	res := httptest.NewRecorder()
	srv.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/open/v1/holiday-calendars", nil))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"region":"CN"`) {
		t.Fatalf("list failed: %d %s", res.Code, res.Body)
	}
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/open/v1/holiday-calendars/CN/2026", nil))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"name":"国庆节"`) {
		t.Fatalf("get failed: %d %s", res.Code, res.Body)
	}

	// Bad year param
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/open/v1/holiday-calendars/CN/abc", nil))
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"invalid_holiday_year"`) {
		t.Fatalf("bad year accepted: %d %s", res.Code, res.Body)
	}

	// Unsupported media type
	res = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/open/v1/holiday-calendars/CN/2026", strings.NewReader(`{"days":[]}`))
	req.Header.Set("Content-Type", "text/plain")
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusUnsupportedMediaType || !strings.Contains(res.Body.String(), `"code":"unsupported_media_type"`) {
		t.Fatalf("text/plain accepted: %d %s", res.Code, res.Body)
	}

	// Strict JSON validation rejections
	for _, body := range []string{
		`{}`,
		`{"days":null}`,
		`{"days":[{"date":"2026-10-01","name":"国庆节"}]}`,
		`{"days":[{"date":"2026-10-01","working":false,"name":""}]}`,
		`{"days":[{"date":"2026-10-01","working":false,"name":"国庆节","extra":true}]}`,
		`{"days":[],"Days":[]}`,
	} {
		putReq := httptest.NewRequest(http.MethodPut, "/open/v1/holiday-calendars/CN/2026", strings.NewReader(body))
		putReq.Header.Set("Content-Type", "application/json")
		putRes := httptest.NewRecorder()
		srv.ServeHTTP(putRes, putReq)
		if putRes.Code != http.StatusBadRequest || !strings.Contains(putRes.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("malformed body %s accepted: %d %s", body, putRes.Code, putRes.Body)
		}
	}

	// Valid PUT & DELETE
	putReq := httptest.NewRequest(http.MethodPut, "/open/v1/holiday-calendars/CN/2026",
		strings.NewReader(`{"days":[{"date":"2026-10-01","working":false,"name":"国庆节"}]}`))
	putReq.Header.Set("Content-Type", "application/json")
	putRes := httptest.NewRecorder()
	srv.ServeHTTP(putRes, putReq)
	if putRes.Code != http.StatusOK || len(stub.replaced.Days) != 1 {
		t.Fatalf("valid PUT failed: %d %s", putRes.Code, putRes.Body)
	}

	delRes := httptest.NewRecorder()
	srv.ServeHTTP(delRes, httptest.NewRequest(http.MethodDelete, "/open/v1/holiday-calendars/CN/2026", nil))
	if delRes.Code != http.StatusNoContent || !stub.deleted {
		t.Fatalf("DELETE failed: %d %s", delRes.Code, delRes.Body)
	}

	// Domain 403 and unexpected 500 masking
	stub.err = errs.Forbidden(errs.CodePlatformAdminRequired, "需要平台管理员权限")
	forbidRes := httptest.NewRecorder()
	srv.ServeHTTP(forbidRes, httptest.NewRequest(http.MethodDelete, "/open/v1/holiday-calendars/CN/2026", nil))
	if forbidRes.Code != http.StatusForbidden || !strings.Contains(forbidRes.Body.String(), `"code":"platform_admin_required"`) {
		t.Fatalf("403 failed: %d %s", forbidRes.Code, forbidRes.Body)
	}

	stub.err = errors.New("raw internal db failure")
	internalRes := httptest.NewRecorder()
	srv.ServeHTTP(internalRes, httptest.NewRequest(http.MethodGet, "/open/v1/holiday-calendars", nil))
	if internalRes.Code != http.StatusInternalServerError || !strings.Contains(internalRes.Body.String(), `"code":"internal"`) ||
		strings.Contains(internalRes.Body.String(), "raw internal db failure") || !loggedInternal {
		t.Fatalf("500 masking failed: %d %s logged=%t", internalRes.Code, internalRes.Body, loggedInternal)
	}
	if len(observedCodes) == 0 {
		t.Fatal("expected error code observer to receive codes")
	}
}

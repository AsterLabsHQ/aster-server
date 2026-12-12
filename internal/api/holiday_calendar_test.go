package api

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/google/uuid"
	"gopkg.in/yaml.v3"
	contract "ones.local/backend/api"
	identityapi "ones.local/backend/internal/api/identity"
	domainplanning "ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/kernel/authz"
)

type holidayCalendarPlanningStub struct {
	list     []domainplanning.HolidayCalendarSummary
	calendar domainplanning.HolidayCalendar
	replaced domainplanning.ReplaceHolidayCalendarInput
	deleted  bool
}

func (s *holidayCalendarPlanningStub) ListHolidayCalendars(context.Context, authz.Subject) ([]domainplanning.HolidayCalendarSummary, error) {
	return s.list, nil
}

func (s *holidayCalendarPlanningStub) HolidayCalendar(context.Context, authz.Subject, string, int) (domainplanning.HolidayCalendar, error) {
	return s.calendar, nil
}

func (s *holidayCalendarPlanningStub) ReplaceHolidayCalendar(_ context.Context, _ domainplanning.HolidayCalendarAuthority, region string, year int, input domainplanning.ReplaceHolidayCalendarInput) (domainplanning.HolidayCalendar, error) {
	s.replaced = input
	s.calendar = domainplanning.HolidayCalendar{
		Region: region, Year: year, Revision: 1, UpdatedAt: time.Unix(1700000000, 0).UTC(), Days: input.Days,
	}
	return s.calendar, nil
}

func (s *holidayCalendarPlanningStub) DeleteHolidayCalendar(context.Context, domainplanning.HolidayCalendarAuthority, string, int) error {
	s.deleted = true
	return nil
}

func TestHolidayCalendarTransportAndValidation(t *testing.T) {
	repo := &workCalendarHTTPStore{
		current: domainplanning.TenantWorkCalendar{StandardDailyMinutes: 480, WorkingWeekdays: []int{1, 2, 3, 4, 5}, Rules: []domainplanning.WorkCalendarRule{}},
	}
	holidays := &holidayCalendarPlanningStub{
		list: []domainplanning.HolidayCalendarSummary{{Region: "CN", Year: 2026, Revision: 1, DayCount: 1, UpdatedAt: time.Unix(1700000000, 0).UTC()}},
		calendar: domainplanning.HolidayCalendar{
			Region: "CN", Year: 2026, Revision: 1, UpdatedAt: time.Unix(1700000000, 0).UTC(),
			Days: []domainplanning.HolidayCalendarDay{{Date: "2026-10-01", Working: false, Name: "国庆节"}},
		},
	}
	server := kratoshttp.NewServer(kratoshttp.Filter(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
			if strings.HasPrefix(request.URL.Path, "/open/v1/holiday-calendars/") && (request.Method == http.MethodPut || request.Method == http.MethodDelete) {
				const raw = "fixture-account-cookie"
				request.AddCookie(&http.Cookie{Name: identityapi.AccountSessionCookieName(true), Value: raw})
				request.Header.Set("X-CSRF-Token", identityapi.AccountSessionCSRF(raw))
			}
			if request.Header.Get("Authorization") == "" && len(request.Cookies()) == 0 {
				request.Header.Set("Authorization", "Bearer "+testToken)
			}
			next.ServeHTTP(response, request)
		})
	}))
	if err := registerFixture(server, Config{Identity: testIdentity(repo), HolidayCalendars: holidays, WorkCalendars: repo, PlatformCalendarAuthorization: func(context.Context, *sql.Tx, string) (uuid.UUID, error) { return uuid.Nil, nil }}); err != nil {
		t.Fatal(err)
	}

	// Invalid holidayRegion types rejected at HTTP boundary.
	for _, body := range []string{
		`{"revision":0,"workingWeekdays":[1],"holidayRegion":null}`,
		`{"revision":0,"workingWeekdays":[1],"holidayRegion":123}`,
		`{"revision":0,"workingWeekdays":[1],"holidayRegion":"CN","holidayRegion":"US"}`,
	} {
		req := httptest.NewRequest(http.MethodPut, "/open/v1/tenant/work-calendar", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("malformed holidayRegion accepted: %d %s", res.Code, res.Body)
		}
	}

	// Valid holidayRegion passes through.
	req := httptest.NewRequest(http.MethodPut, "/open/v1/tenant/work-calendar", strings.NewReader(`{"revision":0,"workingWeekdays":[1],"holidayRegion":"CN"}`))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusOK || repo.update.HolidayRegion != "CN" {
		t.Fatalf("valid holidayRegion failed: %d %s (update=%+v)", res.Code, res.Body, repo.update)
	}

	// List & get holiday calendars.
	listRes := httptest.NewRecorder()
	server.ServeHTTP(listRes, httptest.NewRequest(http.MethodGet, "/open/v1/holiday-calendars", nil))
	if listRes.Code != http.StatusOK || !strings.Contains(listRes.Body.String(), `"region":"CN"`) {
		t.Fatalf("list holiday calendars failed: %d %s", listRes.Code, listRes.Body)
	}
	getRes := httptest.NewRecorder()
	server.ServeHTTP(getRes, httptest.NewRequest(http.MethodGet, "/open/v1/holiday-calendars/CN/2026", nil))
	if getRes.Code != http.StatusOK || !strings.Contains(getRes.Body.String(), `"name":"国庆节"`) {
		t.Fatalf("get holiday calendar failed: %d %s", getRes.Code, getRes.Body)
	}

	// Invalid year parameter rejected.
	badYear := httptest.NewRecorder()
	server.ServeHTTP(badYear, httptest.NewRequest(http.MethodGet, "/open/v1/holiday-calendars/CN/abc", nil))
	if badYear.Code != http.StatusBadRequest || !strings.Contains(badYear.Body.String(), `"code":"invalid_holiday_year"`) {
		t.Fatalf("invalid year was not rejected: %d %s", badYear.Code, badYear.Body)
	}

	// Invalid PUT payloads rejected.
	for _, body := range []string{
		`{}`,
		`{"days":null}`,
		`{"days":[{"date":"2026-10-01","name":"国庆节"}]}`,
		`{"days":[{"date":"2026-10-01","working":false,"name":""}]}`,
		`{"days":[{"date":"2026-10-01","working":false,"name":"国庆节","extra":true}]}`,
	} {
		putReq := httptest.NewRequest(http.MethodPut, "/open/v1/holiday-calendars/CN/2026", strings.NewReader(body))
		putReq.Header.Set("Content-Type", "application/json")
		putRes := httptest.NewRecorder()
		server.ServeHTTP(putRes, putReq)
		if putRes.Code != http.StatusBadRequest || !strings.Contains(putRes.Body.String(), `"code":"invalid_json"`) {
			t.Fatalf("malformed holiday calendar PUT accepted: %s -> %d %s", body, putRes.Code, putRes.Body)
		}
	}

	// Valid PUT and DELETE succeed.
	putReq := httptest.NewRequest(http.MethodPut, "/open/v1/holiday-calendars/CN/2026",
		strings.NewReader(`{"days":[{"date":"2026-10-01","working":false,"name":"国庆节"}]}`))
	putReq.Header.Set("Content-Type", "application/json")
	putRes := httptest.NewRecorder()
	server.ServeHTTP(putRes, putReq)
	if putRes.Code != http.StatusOK || len(holidays.replaced.Days) != 1 {
		t.Fatalf("valid holiday PUT failed: %d %s", putRes.Code, putRes.Body)
	}

	delRes := httptest.NewRecorder()
	server.ServeHTTP(delRes, httptest.NewRequest(http.MethodDelete, "/open/v1/holiday-calendars/CN/2026", nil))
	if delRes.Code != http.StatusNoContent || !holidays.deleted {
		t.Fatalf("holiday DELETE failed: %d %s", delRes.Code, delRes.Body)
	}
}

func TestHolidayCalendarOpenAPI(t *testing.T) {
	var doc struct {
		Paths      map[string]map[string]any `yaml:"paths"`
		Components struct {
			Schemas map[string]any `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(contract.OpenAPI(), &doc); err != nil {
		t.Fatalf("parse OpenAPI: %v", err)
	}
	for _, op := range []struct{ path, method string }{
		{"/open/v1/holiday-calendars", "get"},
		{"/open/v1/holiday-calendars/{region}/{year}", "get"},
		{"/open/v1/holiday-calendars/{region}/{year}", "put"},
		{"/open/v1/holiday-calendars/{region}/{year}", "delete"},
	} {
		if _, ok := doc.Paths[op.path][op.method]; !ok {
			t.Errorf("missing OpenAPI operation %s %s", op.method, op.path)
		}
	}
	for _, schema := range []string{"HolidayRegion", "HolidayCalendarDay", "HolidayCalendarSummary", "HolidayCalendar", "ReplaceHolidayCalendarInput"} {
		if _, ok := doc.Components.Schemas[schema]; !ok {
			t.Errorf("missing OpenAPI schema %s", schema)
		}
	}
}

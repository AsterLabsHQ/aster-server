package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	contract "ones.local/backend/api"
	"ones.local/backend/internal/store"
)

type holidayCalendarHTTPStore struct {
	workCalendarHTTPStore
	list     []store.HolidayCalendarSummary
	calendar store.HolidayCalendar
	replaced store.ReplaceHolidayCalendarInput
	deleted  bool
}

func (s *holidayCalendarHTTPStore) ListHolidayCalendars(context.Context, store.Principal) ([]store.HolidayCalendarSummary, error) {
	return s.list, nil
}

func (s *holidayCalendarHTTPStore) HolidayCalendar(context.Context, store.Principal, string, int) (store.HolidayCalendar, error) {
	return s.calendar, nil
}

func (s *holidayCalendarHTTPStore) ReplaceHolidayCalendar(_ context.Context, _ store.Principal, region string, year int, input store.ReplaceHolidayCalendarInput) (store.HolidayCalendar, error) {
	s.replaced = input
	s.calendar = store.HolidayCalendar{
		Region: region, Year: year, Revision: 1, UpdatedAt: time.Unix(1700000000, 0).UTC(), Days: input.Days,
	}
	return s.calendar, nil
}

func (s *holidayCalendarHTTPStore) DeleteHolidayCalendar(context.Context, store.Principal, string, int) error {
	s.deleted = true
	return nil
}

func TestHolidayCalendarTransportAndValidation(t *testing.T) {
	repo := &holidayCalendarHTTPStore{
		workCalendarHTTPStore: workCalendarHTTPStore{
			current: store.TenantWorkCalendar{StandardDailyMinutes: 480, WorkingWeekdays: []int{1, 2, 3, 4, 5}, Rules: []store.WorkCalendarRule{}},
		},
		list: []store.HolidayCalendarSummary{{Region: "CN", Year: 2026, Revision: 1, DayCount: 1, UpdatedAt: time.Unix(1700000000, 0).UTC()}},
		calendar: store.HolidayCalendar{
			Region: "CN", Year: 2026, Revision: 1, UpdatedAt: time.Unix(1700000000, 0).UTC(),
			Days: []store.HolidayCalendarDay{{Date: "2026-10-01", Working: false, Name: "国庆节"}},
		},
	}
	server := signedInTestServer(t, repo)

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
	if putRes.Code != http.StatusOK || len(repo.replaced.Days) != 1 {
		t.Fatalf("valid holiday PUT failed: %d %s", putRes.Code, putRes.Body)
	}

	delRes := httptest.NewRecorder()
	server.ServeHTTP(delRes, httptest.NewRequest(http.MethodDelete, "/open/v1/holiday-calendars/CN/2026", nil))
	if delRes.Code != http.StatusNoContent || !repo.deleted {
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

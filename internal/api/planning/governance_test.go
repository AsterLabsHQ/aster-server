package planning

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/contracts/planningcontract"
	domainplanning "ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/kernel/authz"
)

type stubPlanningService struct {
	stubHolidayCalendarStore
	TaskTemplatesStore
	NodeTasksStore
	RecordPlanStore
	PlanBaselinesStore
	RecordPlanDraftStore
	CrossProjectPlanStore
	RecordPlanScheduleStore
	calendar         domainplanning.TenantWorkCalendar
	team             domainplanning.PlanningTeam
	entry            domainplanning.WorkTimeEntry
	dateRuleBindings planningcontract.ProjectCrossProjectDateRuleBindings
	personalPlan     planningcontract.RecordNodePersonalPlan
}

func (s *stubPlanningService) TenantWorkCalendar(context.Context, authz.Subject) (domainplanning.TenantWorkCalendar, error) {
	return s.calendar, s.err
}

func (s *stubPlanningService) UpdateTenantWorkCalendar(_ context.Context, _ authz.Subject, _ string, input domainplanning.TenantWorkCalendar) (domainplanning.TenantWorkCalendar, error) {
	return input, s.err
}

func (s *stubPlanningService) PreviewTenantWorkCalendar(context.Context, authz.Subject, domainplanning.WorkCalendarPreviewInput) (domainplanning.WorkCalendarPreview, error) {
	return domainplanning.WorkCalendarPreview{Days: []domainplanning.WorkCalendarDay{}}, s.err
}

func (s *stubPlanningService) PlanningTeams(context.Context, authz.Subject, string) ([]domainplanning.PlanningTeamSummary, error) {
	return []domainplanning.PlanningTeamSummary{s.team.PlanningTeamSummary}, s.err
}

func (s *stubPlanningService) PlanningTeam(context.Context, authz.Subject, string) (domainplanning.PlanningTeam, error) {
	return s.team, s.err
}

func (s *stubPlanningService) CreatePlanningTeam(context.Context, authz.Subject, string, domainplanning.CreatePlanningTeamInput) (domainplanning.PlanningTeam, error) {
	return s.team, s.err
}

func (s *stubPlanningService) UpdatePlanningTeam(context.Context, authz.Subject, string, string, domainplanning.UpdatePlanningTeamInput) (domainplanning.PlanningTeam, error) {
	return s.team, s.err
}

func (s *stubPlanningService) MyWorkTime(context.Context, authz.Subject, domainplanning.WorkTimeEntryListInput) (domainplanning.MyWorkTimeOverview, error) {
	return domainplanning.MyWorkTimeOverview{}, s.err
}

func (s *stubPlanningService) ListWorkTimeEntries(context.Context, authz.Subject, string, string, domainplanning.WorkTimeEntryListInput) (domainplanning.WorkTimeEntryPage, error) {
	return domainplanning.WorkTimeEntryPage{}, s.err
}

func (s *stubPlanningService) WorkTimeSummary(context.Context, authz.Subject, string, string, domainplanning.WorkTimeSummaryInput) (domainplanning.WorkTimeSummary, error) {
	return domainplanning.WorkTimeSummary{}, s.err
}

func (s *stubPlanningService) CreateWorkTimeEntry(context.Context, authz.Subject, string, string, string, domainplanning.CreateWorkTimeEntryInput, string) (domainplanning.WorkTimeEntry, error) {
	return s.entry, s.err
}

func (s *stubPlanningService) UpdateWorkTimeEntry(context.Context, authz.Subject, string, string, string, string, domainplanning.UpdateWorkTimeEntryInput) (domainplanning.WorkTimeEntry, error) {
	return s.entry, s.err
}

func (s *stubPlanningService) VoidWorkTimeEntry(context.Context, authz.Subject, string, string, string, string, int64) (domainplanning.WorkTimeEntry, error) {
	return s.entry, s.err
}

func (s *stubPlanningService) ProjectCrossProjectDateRuleBindings(context.Context, planningcontract.Actor, string) (planningcontract.ProjectCrossProjectDateRuleBindings, error) {
	return s.dateRuleBindings, s.err
}

func (s *stubPlanningService) ReplaceProjectCrossProjectDateRuleBindings(_ context.Context, _ planningcontract.Actor, _ string, input planningcontract.ReplaceProjectCrossProjectDateRuleBindingsInput) (planningcontract.ProjectCrossProjectDateRuleBindings, error) {
	result := s.dateRuleBindings
	result.Revision = input.ExpectedRevision + 1
	result.Bindings = input.Bindings
	return result, s.err
}

func (s *stubPlanningService) GetRecordNodePersonalPlan(context.Context, planningcontract.Actor, string, string, string) (planningcontract.RecordNodePersonalPlan, error) {
	return s.personalPlan, s.err
}

func (s *stubPlanningService) UpdateRecordNodePersonalPlan(_ context.Context, _ planningcontract.Actor, _, _, _ string, input planningcontract.UpdateRecordNodePersonalPlanInput) (planningcontract.RecordNodePersonalPlan, error) {
	result := s.personalPlan
	if input.Mode != "" {
		result.Mode = input.Mode
	}
	if input.ScheduleSet {
		result.OwnSchedule = input.Schedule
	}
	return result, s.err
}

func TestPlanningGovernanceAndWorkTimeAdapterRoutes(t *testing.T) {
	const teamID = "01978c05-7d00-7000-8000-000000000001"
	const recordID = "018dd52a-7628-71dd-9000-aaaa00000010"
	const entryID = "018dd52a-7628-71dd-9000-aaaa00000011"
	now := time.Unix(1700000000, 0).UTC()

	stub := &stubPlanningService{
		calendar: domainplanning.TenantWorkCalendar{StandardDailyMinutes: 480, WorkingWeekdays: []int{1, 2, 3, 4, 5}, Rules: []domainplanning.WorkCalendarRule{}},
		team: domainplanning.PlanningTeam{
			PlanningTeamSummary: domainplanning.PlanningTeamSummary{ID: teamID, Name: "Delivery", Visibility: "spaces", Active: true, Revision: 1, CreatedAt: now, UpdatedAt: now},
			MemberIDs:           []string{"member-a"},
			DepartmentIDs:       []string{},
			SpaceIDs:            []string{"space-a"},
		},
		entry: domainplanning.WorkTimeEntry{
			ID: entryID, ProjectID: "project-a", RecordID: recordID, MemberID: "member-a",
			WorkDate: "2026-10-08", Minutes: 60, Revision: 1, CreatedAt: now, UpdatedAt: now,
		},
	}

	member, err := authz.NewMemberSubject("tenant-a", "member-a")
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(nil, WithService(stub))
	srv := kratoshttp.NewServer()
	root := srv.Route("/")
	var allRoutes []Route
	allRoutes = append(allRoutes, h.WorkCalendarRoutes()...)
	allRoutes = append(allRoutes, h.Routes()...)
	allRoutes = append(allRoutes, h.PlanningTeamRoutes()...)
	allRoutes = append(allRoutes, h.MyWorkTimeRoute())
	allRoutes = append(allRoutes, h.WorkTimeEntryRoutes()...)
	for _, route := range allRoutes {
		r := route
		root.Handle(r.Entry.Method, r.Entry.Path, func(ctx kratoshttp.Context) error {
			ctx.Response().Header().Set("X-Request-ID", "0123456789abcdef0123456789abcdef")
			return r.Handler(ctx, member, "0123456789abcdef0123456789abcdef")
		})
	}

	// Work calendar GET & PUT
	res := httptest.NewRecorder()
	srv.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/open/v1/tenant/work-calendar", nil))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"standardDailyMinutes":480`) {
		t.Fatalf("work calendar GET failed: %d %s", res.Code, res.Body)
	}

	// Planning team POST sets Location header
	postTeam := httptest.NewRequest(http.MethodPost, "/open/v1/planning-teams",
		strings.NewReader(`{"name":"Delivery","visibility":"spaces","memberIds":["member-a"],"spaceIds":["space-a"]}`))
	postTeam.Header.Set("Content-Type", "application/json")
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, postTeam)
	if res.Code != http.StatusCreated || res.Header().Get("Location") != "/open/v1/planning-teams/"+teamID {
		t.Fatalf("planning team POST failed: %d loc=%q %s", res.Code, res.Header().Get("Location"), res.Body)
	}

	// MyWorkTime empty slices serialized as JSON arrays
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/open/v1/my-work/time-entries?startDate=2026-10-08&endDate=2026-10-08", nil))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"days":[]`) || !strings.Contains(res.Body.String(), `"items":[]`) {
		t.Fatalf("my work time GET failed: %d %s", res.Code, res.Body)
	}

	// Work time create requires Idempotency-Key
	entriesPath := "/open/v1/projects/project-a/records/" + recordID + "/time-entries"
	postEntry := httptest.NewRequest(http.MethodPost, entriesPath, strings.NewReader(`{"workDate":"2026-10-08","minutes":60}`))
	postEntry.Header.Set("Content-Type", "application/json")
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, postEntry)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"invalid_idempotency_key"`) {
		t.Fatalf("missing Idempotency-Key accepted: %d %s", res.Code, res.Body)
	}

	postEntry = httptest.NewRequest(http.MethodPost, entriesPath, strings.NewReader(`{"workDate":"2026-10-08","minutes":60}`))
	postEntry.Header.Set("Content-Type", "application/json")
	postEntry.Header.Set("Idempotency-Key", "idem-1")
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, postEntry)
	if res.Code != http.StatusCreated || !strings.Contains(res.Body.String(), entryID) {
		t.Fatalf("valid work time POST failed: %d %s", res.Code, res.Body)
	}
}

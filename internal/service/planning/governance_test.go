package planning

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
)

type stubPlanningService struct {
	stubHolidayCalendarStore
	planningbiz.TaskTemplatesRepo
	planningbiz.NodeTasksRepo
	planningbiz.RecordPlanRepo
	planningbiz.PlanBaselinesRepo
	planningbiz.RecordPlanDraftOperations
	planningbiz.CrossProjectPlanRepo
	planningbiz.RecordPlanScheduleOperations
	calendar         planningbiz.TenantWorkCalendar
	memberWorkTime   planningbiz.MemberWorkTime
	team             planningbiz.PlanningTeam
	entry            planningbiz.WorkTimeEntry
	dateRuleBindings planningmodel.ProjectCrossProjectDateRuleBindings
	personalPlan     planningmodel.RecordNodePersonalPlan
}

func (s *stubPlanningService) TenantWorkCalendar(context.Context, authz.Subject) (planningbiz.TenantWorkCalendar, error) {
	return s.calendar, s.err
}

func (s *stubPlanningService) UpdateTenantWorkCalendar(_ context.Context, _ authz.Subject, _ string, input planningbiz.TenantWorkCalendar) (planningbiz.TenantWorkCalendar, error) {
	return input, s.err
}

func (s *stubPlanningService) PreviewTenantWorkCalendar(context.Context, authz.Subject, planningbiz.WorkCalendarPreviewInput) (planningbiz.WorkCalendarPreview, error) {
	return planningbiz.WorkCalendarPreview{Days: []planningbiz.WorkCalendarDay{}}, s.err
}

func (s *stubPlanningService) MemberWorkTime(_ context.Context, _ authz.Subject, memberID string) (planningbiz.MemberWorkTime, error) {
	result := s.memberWorkTime
	if result.MemberID == "" {
		result.MemberID = memberID
	}
	return result, s.err
}

func (s *stubPlanningService) ReplaceMemberWorkTime(_ context.Context, _ authz.Subject, memberID string, input planningbiz.ReplaceMemberWorkTimeInput) (planningbiz.MemberWorkTime, error) {
	result := planningbiz.MemberWorkTime{
		MemberID:        memberID,
		WorkingWeekdays: input.WorkingWeekdays,
		Absences:        input.Absences,
		Revision:        input.ExpectedRevision + 1,
	}
	s.memberWorkTime = result
	return result, s.err
}

func (s *stubPlanningService) PlanningTeams(context.Context, authz.Subject, string) ([]planningbiz.PlanningTeamSummary, error) {
	return []planningbiz.PlanningTeamSummary{s.team.PlanningTeamSummary}, s.err
}

func (s *stubPlanningService) PlanningTeam(context.Context, authz.Subject, string) (planningbiz.PlanningTeam, error) {
	return s.team, s.err
}

func (s *stubPlanningService) CreatePlanningTeam(context.Context, authz.Subject, string, planningbiz.CreatePlanningTeamInput) (planningbiz.PlanningTeam, error) {
	return s.team, s.err
}

func (s *stubPlanningService) UpdatePlanningTeam(context.Context, authz.Subject, string, string, planningbiz.UpdatePlanningTeamInput) (planningbiz.PlanningTeam, error) {
	return s.team, s.err
}

func (s *stubPlanningService) MyWorkTime(context.Context, authz.Subject, planningbiz.WorkTimeEntryListInput) (planningbiz.MyWorkTimeOverview, error) {
	return planningbiz.MyWorkTimeOverview{}, s.err
}

func (s *stubPlanningService) ListWorkTimeEntries(context.Context, authz.Subject, string, string, planningbiz.WorkTimeEntryListInput) (planningbiz.WorkTimeEntryPage, error) {
	return planningbiz.WorkTimeEntryPage{}, s.err
}

func (s *stubPlanningService) WorkTimeSummary(context.Context, authz.Subject, string, string, planningbiz.WorkTimeSummaryInput) (planningbiz.WorkTimeSummary, error) {
	return planningbiz.WorkTimeSummary{}, s.err
}

func (s *stubPlanningService) CreateWorkTimeEntry(context.Context, authz.Subject, string, string, string, planningbiz.CreateWorkTimeEntryInput, string) (planningbiz.WorkTimeEntry, error) {
	return s.entry, s.err
}

func (s *stubPlanningService) UpdateWorkTimeEntry(context.Context, authz.Subject, string, string, string, string, planningbiz.UpdateWorkTimeEntryInput) (planningbiz.WorkTimeEntry, error) {
	return s.entry, s.err
}

func (s *stubPlanningService) VoidWorkTimeEntry(context.Context, authz.Subject, string, string, string, string, int64) (planningbiz.WorkTimeEntry, error) {
	return s.entry, s.err
}

func (s *stubPlanningService) ProjectCrossProjectDateRuleBindings(context.Context, planningmodel.Actor, string) (planningmodel.ProjectCrossProjectDateRuleBindings, error) {
	return s.dateRuleBindings, s.err
}

func (s *stubPlanningService) ReplaceProjectCrossProjectDateRuleBindings(_ context.Context, _ planningmodel.Actor, _ string, input planningmodel.ReplaceProjectCrossProjectDateRuleBindingsInput) (planningmodel.ProjectCrossProjectDateRuleBindings, error) {
	result := s.dateRuleBindings
	result.Revision = input.ExpectedRevision + 1
	result.Bindings = input.Bindings
	return result, s.err
}

func (s *stubPlanningService) GetRecordNodePersonalPlan(context.Context, planningmodel.Actor, string, string, string) (planningmodel.RecordNodePersonalPlan, error) {
	return s.personalPlan, s.err
}

func (s *stubPlanningService) UpdateRecordNodePersonalPlan(_ context.Context, _ planningmodel.Actor, _, _, _ string, input planningmodel.UpdateRecordNodePersonalPlanInput) (planningmodel.RecordNodePersonalPlan, error) {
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
		calendar: planningbiz.TenantWorkCalendar{StandardDailyMinutes: 480, WorkingWeekdays: []int{1, 2, 3, 4, 5}, Rules: []planningbiz.WorkCalendarRule{}},
		team: planningbiz.PlanningTeam{
			PlanningTeamSummary: planningbiz.PlanningTeamSummary{ID: teamID, Name: "Delivery", Visibility: "spaces", Active: true, Revision: 1, CreatedAt: now, UpdatedAt: now},
			MemberIDs:           []string{"member-a"},
			DepartmentIDs:       []string{},
			SpaceIDs:            []string{"space-a"},
		},
		entry: planningbiz.WorkTimeEntry{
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

	// Member work time GET and PUT handler validation.
	root.Handle(http.MethodGet, "/open/v1/tenant/members/{memberId}/work-time", func(ctx kratoshttp.Context) error {
		ctx.Response().Header().Set("X-Request-ID", "0123456789abcdef0123456789abcdef")
		return h.memberWorkTime(ctx, member, "0123456789abcdef0123456789abcdef")
	})
	root.Handle(http.MethodPut, "/open/v1/tenant/members/{memberId}/work-time", func(ctx kratoshttp.Context) error {
		ctx.Response().Header().Set("X-Request-ID", "0123456789abcdef0123456789abcdef")
		return h.replaceMemberWorkTime(ctx, member, "0123456789abcdef0123456789abcdef")
	})

	const memberWorkTimePath = "/open/v1/tenant/members/member-a/work-time"
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, httptest.NewRequest(http.MethodGet, memberWorkTimePath, nil))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"workingWeekdays":[]`) || !strings.Contains(res.Body.String(), `"absences":[]`) {
		t.Fatalf("member work time GET failed: %d %s", res.Code, res.Body)
	}
	for _, invalid := range []string{
		`{"workingWeekdays":[],"absences":[]}`,
		`{"expectedRevision":-1,"workingWeekdays":[],"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[],"absences":null}`,
		`{"expectedRevision":0,"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":null,"absences":[]}`,
		`{"expectedRevision":0,"dailyMinutes":360,"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[],"dailyMinutes":null,"absences":[]}`,
		`{"expectedRevision":0,"WorkingWeekdays":[],"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[],"workingWeekdays":[],"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":{},"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[null],"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[1],"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[{"weekday":1}],"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[{"minutes":1}],"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[{"weekday":1,"minutes":null}],"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[{"weekday":"1","minutes":1}],"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[{"weekday":1,"minutes":420.5}],"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[{"weekday":1,"weekday":2,"minutes":60}],"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[{"Weekday":1,"minutes":60}],"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[{"weekday":1,"minutes":60,"extra":1}],"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[],"absences":[{"startDate":"2026-06-02","endDate":"2026-06-02"}]}`,
		`{"expectedRevision":0,"workingWeekdays":[],"absences":[{"startDate":"2026-06-02","endDate":"2026-06-02","minutes":0,"reason":"sick"}]}`,
		`{"expectedRevision":0,"workingWeekdays":[],"absences":[{"startDate":"2026-06-02","endDate":"2026-06-02","minutes":-1}]}`,
	} {
		req := httptest.NewRequest(http.MethodPut, memberWorkTimePath, strings.NewReader(invalid))
		req.Header.Set("Content-Type", "application/json")
		res = httptest.NewRecorder()
		srv.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"invalid_json"`) {
			t.Fatalf("malformed member work time %s returned %d: %s", invalid, res.Code, res.Body)
		}
	}
	putWT := httptest.NewRequest(http.MethodPut, memberWorkTimePath,
		strings.NewReader(`{"expectedRevision":0,"workingWeekdays":[{"weekday":2,"minutes":360}],"absences":[{"startDate":"2026-06-02","endDate":"2026-06-03","minutes":0}]}`))
	putWT.Header.Set("Content-Type", "application/json")
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, putWT)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"workingWeekdays":[{"weekday":2,"minutes":360}]`) || !strings.Contains(res.Body.String(), `"revision":1`) {
		t.Fatalf("valid member work time PUT failed: %d %s", res.Code, res.Body)
	}
	resetWT := httptest.NewRequest(http.MethodPut, memberWorkTimePath,
		strings.NewReader(`{"expectedRevision":1,"workingWeekdays":[],"absences":[]}`))
	resetWT.Header.Set("Content-Type", "application/json")
	res = httptest.NewRecorder()
	srv.ServeHTTP(res, resetWT)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"workingWeekdays":[]`) || !strings.Contains(res.Body.String(), `"revision":2`) {
		t.Fatalf("member work time reset failed: %d %s", res.Code, res.Body)
	}
}

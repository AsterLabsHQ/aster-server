package server_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

func TestMemberWorkTimeHTTPOnPostgres(t *testing.T) {
	w := newAuthzWorkItemWorld(t)
	h := w.http
	path := "/open/v1/tenant/members/" + w.editor.MemberID + "/work-time"
	initial := configurationHTTPDecode[planningbiz.MemberWorkTime](h, http.MethodGet, path, w.reader, nil, http.StatusOK)
	if initial.MemberID != w.editor.MemberID || initial.Revision != 0 || initial.UpdatedAt != nil ||
		initial.WorkingWeekdays == nil || len(initial.WorkingWeekdays) != 0 || initial.Absences == nil || len(initial.Absences) != 0 {
		t.Fatalf("unexpected unsaved settings: %+v", initial)
	}
	empty := json.RawMessage(`{"expectedRevision":0,"workingWeekdays":[],"absences":[]}`)
	h.expectProblem(http.MethodGet, path, w.readOnly, nil, http.StatusNotFound, "tenant_member_not_found")
	h.expectProblem(http.MethodPut, path, w.readOnly, empty, http.StatusNotFound, "tenant_member_not_found")
	for _, body := range []string{
		`{"expectedRevision":0,"dailyMinutes":360,"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[],"dailyMinutes":360,"absences":[]}`,
		`{"expectedRevision":0,"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":null,"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[],"absences":null}`,
		`{"expectedRevision":0,"workingWeekdays":[{"weekday":1}],"absences":[]}`,
	} {
		h.expectProblem(http.MethodPut, path, w.reader, json.RawMessage(body), http.StatusBadRequest, "invalid_json")
	}
	h.expectProblem(http.MethodPut, path, w.reader, map[string]string{"workingWeekdays": strings.Repeat("x", 1<<16)}, http.StatusRequestEntityTooLarge, "body_too_large")
	for _, body := range []string{
		`{"expectedRevision":0,"workingWeekdays":[{"weekday":1,"minutes":1},{"weekday":1,"minutes":1440}],"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[{"weekday":7,"minutes":0}],"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[{"weekday":8,"minutes":360}],"absences":[]}`,
		`{"expectedRevision":0,"workingWeekdays":[],"absences":[{"startDate":"2027-01-01","endDate":"2026-12-31","minutes":0}]}`,
	} {
		h.expectProblem(http.MethodPut, path, w.reader, json.RawMessage(body), http.StatusBadRequest, "invalid_member_work_time")
	}
	input := planningbiz.ReplaceMemberWorkTimeInput{
		WorkingWeekdays: []planningbiz.MemberWorkTimeWeekday{
			{Weekday: 7, Minutes: 60}, {Weekday: 5, Minutes: 360}, {Weekday: 4, Minutes: 120},
			{Weekday: 3, Minutes: 300}, {Weekday: 1, Minutes: 600},
		},
		Absences: []planningbiz.MemberWorkTimeAbsence{{StartDate: "2026-12-31", EndDate: "2027-01-03", Minutes: 180}},
	}
	saved := configurationHTTPDecode[planningbiz.MemberWorkTime](h, http.MethodPut, path, w.reader, input, http.StatusOK)
	h.expectProblem(http.MethodPut, path, w.owner, input, http.StatusConflict, "stale_member_work_time_revision")
	input.ExpectedRevision = 1
	slices.Reverse(input.WorkingWeekdays)
	same := configurationHTTPDecode[planningbiz.MemberWorkTime](h, http.MethodPut, path, w.owner, input, http.StatusOK)
	read := configurationHTTPDecode[planningbiz.MemberWorkTime](h, http.MethodGet, path, w.owner, nil, http.StatusOK)
	for _, result := range []planningbiz.MemberWorkTime{saved, same, read} {
		if result.Revision != 1 || result.UpdatedAt == nil || !result.UpdatedAt.Equal(*saved.UpdatedAt) ||
			!slices.Equal(result.WorkingWeekdays, input.WorkingWeekdays) || !slices.Equal(result.Absences, input.Absences) {
			t.Fatalf("weekday order or revision changed: %+v", result)
		}
	}

	h.request(http.MethodPut, "/open/v1/tenant/work-calendar", w.owner, json.RawMessage(`{
		"revision":0,"standardDailyMinutes":480,"workingWeekdays":[1,2,3,4,5],"dailyWorkTimeLimitMinutes":720,
		"rules":[{"date":"2026-12-30","working":false},{"date":"2027-01-03","working":true}]}`), http.StatusOK)
	const report = "/open/v1/my-work/time-entries?startDate=2026-12-01&endDate=2027-01-31"
	overview := configurationHTTPDecode[planningbiz.MyWorkTimeOverview](h, http.MethodGet, report, w.reader, nil, http.StatusOK)
	// Eight Mondays, eight working Wednesdays, nine Thursdays, eight full Fridays,
	// one capped Friday and a working Sunday across the two months.
	const available = 8*600 + 8*300 + 9*120 + 8*360 + 180 + 60
	const standard = 44 * 480
	want := []int64{600, 0, 0, 120, 180, 0, 60, 600}
	if len(overview.Days) != 62 || overview.TotalAvailableMinutes != available || overview.TotalStandardMinutes != standard ||
		overview.DailyWorkTimeLimitMinutes == nil || *overview.DailyWorkTimeLimitMinutes != 720 {
		t.Fatalf("unexpected year-end totals: %+v", overview)
	}
	for i, day := range overview.Days[27:35] {
		if day.AvailableMinutes != want[i] || (day.AvailableSaturationPercent == nil) != (want[i] == 0) {
			t.Errorf("availability on %s: %+v, want %d", day.WorkDate, day, want[i])
		}
	}
	cleared := configurationHTTPDecode[planningbiz.MemberWorkTime](h, http.MethodPut, path, w.owner,
		json.RawMessage(`{"expectedRevision":1,"workingWeekdays":[],"absences":[]}`), http.StatusOK)
	if cleared.Revision != 2 || cleared.WorkingWeekdays == nil || len(cleared.WorkingWeekdays) != 0 || cleared.Absences == nil || len(cleared.Absences) != 0 {
		t.Fatalf("reset did not return explicit empty lists: %+v", cleared)
	}
	overview = configurationHTTPDecode[planningbiz.MyWorkTimeOverview](h, http.MethodGet, report, w.reader, nil, http.StatusOK)
	if overview.TotalAvailableMinutes != standard {
		t.Fatalf("saved empty week did not use the organization calendar: %+v", overview)
	}
	authzWorldResult(w.identity.SetTenantMemberActive(w.ctx, identityTestSubject(t, w.admin), w.admin.RequestID, w.editor.MemberID, false)).require(t)
	h.expectProblem(http.MethodGet, path, w.owner, nil, http.StatusNotFound, "tenant_member_not_found")
	h.expectProblem(http.MethodPut, path, w.owner, empty, http.StatusNotFound, "tenant_member_not_found")
}

func TestMyWorkTimeHTTPOnPostgres(t *testing.T) {
	w := newAuthzWorkItemWorld(t)
	w.http.request(http.MethodPut, "/open/v1/tenant/work-calendar", w.owner, json.RawMessage(`{
		"revision":0,"standardDailyMinutes":480,"workingWeekdays":[1,2,3,4,5],"dailyWorkTimeLimitMinutes":240}`), http.StatusOK)
	w.http.request(http.MethodPut, "/open/v1/tenant/members/"+w.editor.MemberID+"/work-time", w.reader,
		json.RawMessage(`{"expectedRevision":0,"workingWeekdays":[{"weekday":4,"minutes":30}],"absences":[]}`), http.StatusOK)
	plain := w.ticket("Unnumbered", "hidden review note", "1", false)
	cfg := authzWorldResult(w.definitions.Config(w.ctx, w.adminActor, w.project.ID)).require(t)
	authzWorldResult(w.definitions.PublishConfig(w.ctx, w.adminActor, w.project.ID, configmodel.ProjectContentInput{
		Revision:           cfg.Revision,
		RecordNumberSeries: []configmodel.RecordNumberSeries{{ID: "delivery", Prefix: "REL", TypeIDs: []string{"ticket-world"}}},
	})).require(t)
	numbered := w.ticket("Release", "hidden review note", "2", false)
	restricted := w.ticket("No longer visible", "hidden review note", "3", false)
	log := func(id, date, key string, minutes int) planningbiz.WorkTimeEntry {
		t.Helper()
		request := authzImportJSON(t, http.MethodPost, "/open/v1/projects/"+w.project.ID+"/records/"+id+"/time-entries", key,
			planningbiz.CreateWorkTimeEntryInput{WorkDate: date, Minutes: minutes})
		return authzImportDecode[planningbiz.WorkTimeEntry](t, request.query(w.http, w.reader), http.StatusCreated)
	}
	log(plain.ID, "2026-12-31", "plain", 15)
	entry := log(numbered.ID, "2027-01-01", "numbered", 45)
	if replay := log(numbered.ID, "2027-01-01", "numbered", 45); entry.ID != replay.ID {
		t.Fatal("replaying an entry created a second ID")
	}
	log(restricted.ID, "2027-01-01", "restricted", 180)
	// Friday is unlisted. The organization limit still admits 225 minutes and refuses 241.
	over := authzImportJSON(t, http.MethodPost, "/open/v1/projects/"+w.project.ID+"/records/"+numbered.ID+"/time-entries",
		"over-limit", planningbiz.CreateWorkTimeEntryInput{WorkDate: "2027-01-01", Minutes: 16})
	authzImportProblem(t, over.query(w.http, w.reader), http.StatusConflict, "work_time_daily_limit_exceeded")
	authzWorldResult(updateAPITestRecord(t, w.workItems, w.ctx, w.admin, w.project.ID, restricted.ID, workitemtx.UpdateRecordTxInput{
		Revision: restricted.Revision, Values: map[string]json.RawMessage{"private-world": json.RawMessage("true")},
	})).require(t)
	actor := workItemActorForAPITest(t, w.admin)
	current := authzWorldResult(w.workItems.Record(w.ctx, actor, w.project.ID, numbered.ID)).require(t)
	authzWorldResult(w.workItems.SetRecordArchived(w.ctx, actor, w.project.ID, numbered.ID, current.WorkItemRevision, true)).require(t)

	const path = "/open/v1/my-work/time-entries?startDate=2026-12-31&endDate=2027-01-01&limit=1"
	page := func(suffix string) planningbiz.MyWorkTimeOverview {
		t.Helper()
		raw := w.http.request(http.MethodGet, path+suffix, w.reader, nil, http.StatusOK)
		for _, hidden := range []string{"hidden review note", "notes-world", restricted.ID, restricted.Title, "REL-2"} {
			if bytes.Contains(raw, []byte(hidden)) {
				t.Fatalf("personal work time disclosed %q", hidden)
			}
		}
		var result planningbiz.MyWorkTimeOverview
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		if len(result.Items) != 1 || result.Items[0].SpaceID != w.project.SpaceID ||
			result.EntryCount != 2 || result.TotalActualMinutes != 60 || result.TotalAvailableMinutes != 30 ||
			result.TotalStandardMinutes != 960 || result.AvailableSaturationPercent == nil || *result.AvailableSaturationPercent != "200" {
			t.Fatalf("unexpected personal work time page: %+v", result)
		}
		if suffix != "" && bytes.Contains(raw, []byte(`"displayCode"`)) {
			t.Fatal("unnumbered entry included a display code")
		}
		return result
	}
	first := page("")
	if first.Items[0].ID != entry.ID || first.Items[0].DisplayCode != "REL-1" || first.NextCursor == "" {
		t.Fatalf("archived work item did not retain its display code: %+v", first)
	}
	next := "&cursor=" + url.QueryEscape(first.NextCursor)
	last := page(next)
	if last.Items[0].RecordID != plain.ID || last.NextCursor != "" {
		t.Fatalf("unexpected continuation: %+v", last)
	}
	w.http.expectProblem(http.MethodGet, path+next, w.owner, nil, http.StatusBadRequest, "invalid_cursor")
}

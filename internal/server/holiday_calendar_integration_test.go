package server_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	providers "github.com/AsterLabsHQ/aster-server/internal/data"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	identitydata "github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	identityapi "github.com/AsterLabsHQ/aster-server/internal/service/identity"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func openEmptyHolidayTestDB(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("ONES_TEST_DATABASE_URL is not set")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	admin := stdlib.OpenDB(*config)
	t.Cleanup(func() { admin.Close() })
	schema := pgx.Identifier{"ones_holiday_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanup, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	config.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*config)
	t.Cleanup(func() { db.Close() })
	return db
}

func TestHolidayCalendarMigrationAndHTTPOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	db := openEmptyHolidayTestDB(t, ctx)

	// M3 rollback check: a failing seed hook must roll back schema_migrations and tables atomically.
	sentinel := errors.New("injected holiday seed failure")
	if err := schema.Migrate(ctx, db, func(context.Context, *sql.Tx) error { return sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("expected injected seed failure, got %v", err)
	}
	var tableCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = current_schema()`).Scan(&tableCount); err != nil {
		t.Fatal(err)
	}
	if tableCount != 0 {
		t.Fatalf("failed migration hook left %d tables in schema", tableCount)
	}

	// First migration with built-in holiday seed succeeds on empty DB.
	if err := schema.Migrate(ctx, db, planning.SeedBuiltinHolidayCalendars); err != nil {
		t.Fatal(err)
	}

	identity := newIdentityTestService(db)
	planningSvc := providers.NewPlanningService(platformdb.NewTxManager(db), identity.RequirePlatformAdminSessionTx)

	tenant, err := identity.CreateTenant(ctx, identitydata.CreateTenantInput{
		Slug: "holiday-http", Name: "节假日验证组织", OwnerLogin: "holiday-admin", OwnerName: "租户管理员",
	})
	if err != nil {
		t.Fatal(err)
	}
	tenantAdmin := testworld.Actor{TenantID: tenant.TenantID, MemberID: tenant.MemberID}
	ordinaryMember, err := identity.CreateTenantMember(ctx, identityTestSubject(t, tenantAdmin), tenantAdmin.RequestID, identitybiz.CreateTenantMemberInput{
		Kind: identitydata.MemberKindHuman, Name: "Ordinary member", Login: "ordinary.holiday",
	})
	if err != nil {
		t.Fatal(err)
	}
	platformAdmin, err := identity.CreatePlatformAdmin(ctx, "holiday-platform@example.test", "Platform holiday admin")
	if err != nil {
		t.Fatal(err)
	}
	accountSession, err := identity.CompleteAccountPasswordSetup(ctx, platformAdmin.Setup.Token, "fixture-calendar-password")
	if err != nil {
		t.Fatal(err)
	}

	platform := newOpenPlatformTestService(db)
	subject := openPlatformTestSubject(t, tenantAdmin)
	appDef, err := platform.CreateApplication(ctx, subject, "holiday-calendar-http-test", openplatformbiz.CreateApplicationInput{
		Name:   "Holiday Probe App",
		Scopes: []string{openplatformbiz.ApplicationScopeProjectsRead},
	})
	if err != nil {
		t.Fatal(err)
	}
	installed, err := platform.InstallApplication(ctx, subject, "holiday-calendar-http-test", openplatformbiz.InstallApplicationInput{
		ApplicationID: appDef.ID,
		Scopes:        []string{openplatformbiz.ApplicationScopeProjectsRead},
	})
	if err != nil {
		t.Fatal(err)
	}
	appToken, err := platform.IssueApplicationToken(ctx, installed.Installation.TenantID, installed.ClientID, installed.ClientSecret, []string{openplatformbiz.ApplicationScopeProjectsRead})
	if err != nil {
		t.Fatal(err)
	}

	authFor := func(memberID string) string {
		t.Helper()
		principal := testworld.Actor{TenantID: tenant.TenantID, MemberID: memberID}
		issued, err := identity.IssueMemberAccessToken(ctx, identityTestSubject(t, principal), memberID, identitybiz.IssueMemberAccessTokenInput{Name: "holiday http test"})
		if err != nil {
			t.Fatal(err)
		}
		return "Bearer " + issued.Token
	}
	tenantAdminAuth := authFor(tenantAdmin.MemberID)
	ordinaryAuth := authFor(ordinaryMember.ID)
	const platformOnlyAuth = "fixture-platform-account"
	appAuth := "Bearer " + appToken.AccessToken

	listener := httptest.NewUnstartedServer(nil)
	publicHost := listener.Listener.Addr().String()
	addresses, err := conf.NewTenantAddresses("single", publicHost, true)
	if err != nil {
		t.Fatal(err)
	}
	handler := kratoshttp.NewServer(kratoshttp.Timeout(10 * time.Second))
	if err := api.Register(handler, api.Config{
		Identity:           identity,
		PlainHTTP:          true,
		TenantAddresses:    addresses,
		TenantLookup:       identity,
		MemberTokenIsHuman: providers.NewMemberTokenHumanCheck(db),

		HolidayCalendars: planningSvc,
		Planning:         planningbiz.NewUsecase(planningSvc),
		OpenPlatform:     platform,
	}); err != nil {
		t.Fatal(err)
	}
	listener.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == platformOnlyAuth {
			r.Header.Del("Authorization")
			r.AddCookie(&http.Cookie{Name: identityapi.AccountSessionCookieName(false), Value: accountSession.Token})
			r.Header.Set("X-CSRF-Token", identityapi.AccountSessionCSRF(accountSession.Token))
		}
		handler.ServeHTTP(w, r)
	})
	listener.Start()
	server := listener
	defer server.Close()
	h := configurationHTTP{t, ctx, server}

	// Built-in CN 2026 & 2027 are visible to ordinary tenant members.
	list := configurationHTTPDecode[struct {
		Calendars []planningbiz.HolidayCalendarSummary `json:"calendars"`
	}](h, http.MethodGet, "/open/v1/holiday-calendars", ordinaryAuth, nil, http.StatusOK)
	if len(list.Calendars) < 2 {
		t.Fatalf("expected built-in CN 2026/2027 holiday calendars, got %+v", list.Calendars)
	}
	cn2026 := configurationHTTPDecode[planningbiz.HolidayCalendar](h, http.MethodGet, "/open/v1/holiday-calendars/CN/2026", ordinaryAuth, nil, http.StatusOK)
	if cn2026.Revision != 1 || len(cn2026.Days) == 0 {
		t.Fatalf("unexpected CN 2026 calendar: %+v", cn2026)
	}

	// Non-platform-admins (ordinary member, tenant admin, installation) cannot mutate platform holiday calendars.
	sample := planningbiz.ReplaceHolidayCalendarInput{Days: []planningbiz.HolidayCalendarDay{
		{Date: "2028-01-01", Working: false, Name: "元旦"},
	}}
	for _, tc := range []struct {
		auth string
		code string
	}{
		{ordinaryAuth, "unauthenticated"},
		{tenantAdminAuth, "unauthenticated"},
		{appAuth, "unauthenticated"},
	} {
		putErr := configurationHTTPDecode[struct{ Code string }](h, http.MethodPut, "/open/v1/holiday-calendars/CN/2028", tc.auth, sample, http.StatusUnauthorized)
		if putErr.Code != tc.code {
			t.Fatalf("PUT holiday calendar error code = %q, want %q", putErr.Code, tc.code)
		}
		delErr := configurationHTTPDecode[struct{ Code string }](h, http.MethodDelete, "/open/v1/holiday-calendars/CN/2026", tc.auth, nil, http.StatusUnauthorized)
		if delErr.Code != tc.code {
			t.Fatalf("DELETE holiday calendar error code = %q, want %q", delErr.Code, tc.code)
		}
	}

	// Platform-admin-only member can manage holiday calendars without gaining tenant-admin privileges.
	configurationHTTPDecode[planningbiz.HolidayCalendar](h, http.MethodPut, "/open/v1/holiday-calendars/ZZ/2028", platformOnlyAuth, sample, http.StatusOK)
	h.request(http.MethodDelete, "/open/v1/holiday-calendars/ZZ/2028", platformOnlyAuth, nil, http.StatusNoContent)
	tenantErr := configurationHTTPDecode[struct{ Code string }](h, http.MethodGet, "/open/v1/tenant/members", platformOnlyAuth, nil, http.StatusUnauthorized)
	if tenantErr.Code != "unauthenticated" {
		t.Fatalf("platform-admin-only member accessed tenant members: %q", tenantErr.Code)
	}

	// Validation rules enforced via HTTP + planning domain service.
	badRegion := configurationHTTPDecode[struct{ Code string }](h, http.MethodPut, "/open/v1/holiday-calendars/cn/2028", platformOnlyAuth, sample, http.StatusBadRequest)
	if badRegion.Code != "invalid_holiday_region" {
		t.Fatalf("bad region code = %q, want invalid_holiday_region", badRegion.Code)
	}
	badYear := configurationHTTPDecode[struct{ Code string }](h, http.MethodPut, "/open/v1/holiday-calendars/CN/1969", platformOnlyAuth, sample, http.StatusBadRequest)
	if badYear.Code != "invalid_holiday_year" {
		t.Fatalf("bad year code = %q, want invalid_holiday_year", badYear.Code)
	}
	crossYear := configurationHTTPDecode[struct{ Code string }](h, http.MethodPut, "/open/v1/holiday-calendars/CN/2028", platformOnlyAuth,
		planningbiz.ReplaceHolidayCalendarInput{Days: []planningbiz.HolidayCalendarDay{{Date: "2027-12-31", Working: false, Name: "跨年错误"}}}, http.StatusBadRequest)
	if crossYear.Code != "invalid_holiday_calendar" {
		t.Fatalf("cross year code = %q, want invalid_holiday_calendar", crossYear.Code)
	}
	dupDay := configurationHTTPDecode[struct{ Code string }](h, http.MethodPut, "/open/v1/holiday-calendars/CN/2028", platformOnlyAuth,
		planningbiz.ReplaceHolidayCalendarInput{Days: []planningbiz.HolidayCalendarDay{
			{Date: "2028-01-01", Working: false, Name: "元旦"},
			{Date: "2028-01-01", Working: true, Name: "重复日期"},
		}}, http.StatusBadRequest)
	if dupDay.Code != "duplicate_holiday_date" {
		t.Fatalf("duplicate date code = %q, want duplicate_holiday_date", dupDay.Code)
	}

	// Create + replace bumps revision and repeat Migrate stays idempotent.
	created := configurationHTTPDecode[planningbiz.HolidayCalendar](h, http.MethodPut, "/open/v1/holiday-calendars/US/2026", platformOnlyAuth,
		planningbiz.ReplaceHolidayCalendarInput{Days: []planningbiz.HolidayCalendarDay{
			{Date: "2026-07-04", Working: false, Name: "Independence Day"},
			{Date: "2026-01-01", Working: false, Name: "New Year's Day"},
		}}, http.StatusOK)
	if created.Revision != 1 || len(created.Days) != 2 || created.Days[0].Date != "2026-01-01" {
		t.Fatalf("unexpected imported US 2026 calendar: %+v", created)
	}
	replaced := configurationHTTPDecode[planningbiz.HolidayCalendar](h, http.MethodPut, "/open/v1/holiday-calendars/US/2026", platformOnlyAuth,
		planningbiz.ReplaceHolidayCalendarInput{Days: []planningbiz.HolidayCalendarDay{
			{Date: "2026-01-01", Working: false, Name: "New Year's Day"},
		}}, http.StatusOK)
	if replaced.Revision != 2 || len(replaced.Days) != 1 {
		t.Fatalf("replace did not bump revision: %+v", replaced)
	}
	if err := schema.Migrate(ctx, db, planning.SeedBuiltinHolidayCalendars); err != nil {
		t.Fatal(err)
	}
	stillCN2026 := configurationHTTPDecode[planningbiz.HolidayCalendar](h, http.MethodGet, "/open/v1/holiday-calendars/CN/2026", ordinaryAuth, nil, http.StatusOK)
	if stillCN2026.Revision != 1 {
		t.Fatalf("repeat Migrate altered CN 2026 revision: %+v", stillCN2026)
	}
	h.request(http.MethodDelete, "/open/v1/holiday-calendars/US/2026", platformOnlyAuth, nil, http.StatusNoContent)
	missingDel := configurationHTTPDecode[struct{ Code string }](h, http.MethodDelete, "/open/v1/holiday-calendars/US/2026", platformOnlyAuth, nil, http.StatusNotFound)
	if missingDel.Code != "holiday_calendar_not_found" {
		t.Fatalf("delete missing code = %q, want holiday_calendar_not_found", missingDel.Code)
	}

	// Tenant work calendar preview consumes planning holiday lookup in the same snapshot:
	// precedence rule > holiday > weekday, plus missing year reporting.
	updatedCal := configurationHTTPDecode[planningbiz.TenantWorkCalendar](h, http.MethodPut, "/open/v1/tenant/work-calendar", tenantAdminAuth,
		map[string]any{
			"revision":        0,
			"workingWeekdays": []int{1, 2, 3, 4, 5},
			"holidayRegion":   "CN",
			"rules":           []map[string]any{{"date": "2026-10-01", "working": true}},
		}, http.StatusOK)
	if updatedCal.HolidayRegion != "CN" {
		t.Fatalf("expected holidayRegion CN, got %+v", updatedCal)
	}
	preview := configurationHTTPDecode[planningbiz.WorkCalendarPreview](h, http.MethodPost, "/open/v1/tenant/work-calendar:preview", ordinaryAuth,
		planningbiz.WorkCalendarPreviewInput{StartDate: "2026-09-30", EndDate: "2026-10-11"}, http.StatusOK)
	if preview.HolidayRegion != "CN" || preview.HolidayDataMissing || len(preview.MissingHolidayYears) != 0 {
		t.Fatalf("unexpected holiday preview metadata for CN 2026: %+v", preview)
	}
	byDate := map[string]planningbiz.WorkCalendarDay{}
	for _, day := range preview.Days {
		byDate[day.Date] = day
	}
	checkDay := func(date string, working bool, source, name string) {
		t.Helper()
		got, ok := byDate[date]
		if !ok {
			t.Fatalf("missing preview date %s", date)
		}
		if got.Working != working || got.Source != source || got.HolidayName != name {
			t.Errorf("%s: got %+v, want working=%t source=%q name=%q", date, got, working, source, name)
		}
	}
	checkDay("2026-09-30", true, "weekday", "")
	checkDay("2026-10-01", true, "rule", "")
	checkDay("2026-10-02", false, "holiday", "国庆节")
	checkDay("2026-10-07", false, "holiday", "国庆节")
	checkDay("2026-10-08", true, "weekday", "")
	checkDay("2026-10-10", true, "holiday", "国庆节调休")
	checkDay("2026-10-11", false, "weekday", "")

	missingPreview := configurationHTTPDecode[planningbiz.WorkCalendarPreview](h, http.MethodPost, "/open/v1/tenant/work-calendar:preview", ordinaryAuth,
		planningbiz.WorkCalendarPreviewInput{StartDate: "2027-12-31", EndDate: "2028-01-03"}, http.StatusOK)
	if !missingPreview.HolidayDataMissing || !slices.Equal(missingPreview.MissingHolidayYears, []int{2028}) {
		t.Fatalf("expected missing 2028 holiday data flag, got %+v", missingPreview)
	}
	lastDay := missingPreview.Days[len(missingPreview.Days)-1]
	if lastDay.Date != "2028-01-03" || !lastDay.Working || lastDay.Source != "weekday" {
		t.Fatalf("missing holiday year did not fall back to weekday: %+v", lastDay)
	}
}

func TestRecordPlanScheduleUsesRegionalHolidaysWithoutAutoRescheduleOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	db := openEmptyHolidayTestDB(t, ctx)
	if err := schema.Migrate(ctx, db, planning.SeedBuiltinHolidayCalendars); err != nil {
		t.Fatal(err)
	}

	identity := newIdentityTestService(db)
	planningSvc := providers.NewPlanningService(platformdb.NewTxManager(db), nil)

	tenant, err := identity.CreateTenant(ctx, identitydata.CreateTenantInput{
		Slug: "holiday-schedule", Name: "节假日排期组织", OwnerLogin: "schedule-admin", OwnerName: "排期管理员",
	})
	if err != nil {
		t.Fatal(err)
	}
	admin := testworld.Actor{TenantID: tenant.TenantID, MemberID: tenant.MemberID, RequestID: "holiday-schedule"}

	if _, err := planningSvc.UpdateTenantWorkCalendar(ctx, identityTestSubject(t, admin), admin.RequestID, planningbiz.TenantWorkCalendar{
		Revision:        0,
		WorkingWeekdays: []int{1, 2, 3, 4, 5},
		HolidayRegion:   "CN",
	}); err != nil {
		t.Fatal(err)
	}

	definitions := newDefinitionTestService(db, identity)
	adminActor := definitionActorForAPITest(t, admin)
	space, err := definitions.CreateSpace(ctx, adminActor, "节假日排期空间")
	if err != nil {
		t.Fatal(err)
	}
	def := configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{
			{
				ID: "delivery", Key: "delivery", Name: "交付事项",
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "extended"}, {FieldID: "evidence"}},
				RoleIDs:       []string{"lead", "developer", "qa"},
				WorkflowIDs:   []string{"delivery-flow"}, DefaultWorkflowID: "delivery-flow",
			},
			{ID: "work-task", Key: "work-task", Name: "研发任务", IsTask: true},
		},
		Fields: []configmodel.ProjectField{
			{ID: "extended", Key: "extended", Name: "需要完整验证", Kind: "boolean"},
			{ID: "evidence", Key: "evidence", Name: "验证记录", Kind: "text"},
		},
		Roles: []configmodel.ProjectRoleDefinition{
			{ID: "lead", Key: "lead", Name: "负责人"},
			{ID: "developer", Key: "developer", Name: "实施人"},
			{ID: "qa", Key: "qa", Name: "验证人", Multiple: true},
		},
		Workflows: []configmodel.ProjectWorkflow{{
			ID: "delivery-flow", Key: "delivery-flow", Name: "分支交付", InitialStatusID: "draft",
			Statuses: []configmodel.WorkflowStatus{
				{ID: "draft", Name: "待开始", Category: "todo"},
				{ID: "building", Name: "处理中", Category: "in_progress"},
				{ID: "released", Name: "已交付", Category: "done"},
			},
			NodeFlow: &configmodel.ProjectNodeFlow{
				StartNodeID: "intake", InProgressStatusID: "building", CompletedStatusID: "released",
				Nodes: []configmodel.ProjectWorkflowNode{
					{ID: "intake", Name: "受理", Completion: "any", RoleIDs: []string{"lead"}, FormID: "routing-form"},
					{ID: "build", Name: "实施", Completion: "any", RoleIDs: []string{"developer"}},
					{ID: "verify", Name: "完整验证", Completion: "all", RoleIDs: []string{"qa"}, FormID: "verification-form"},
					{ID: "quick", Name: "快速检查", Completion: "any", RoleIDs: []string{"qa"}},
					{ID: "ship", Name: "交付", Completion: "any", RoleIDs: []string{"lead"}, ReturnToNodeIDs: []string{"intake", "quick"}},
				},
				Edges: []configmodel.ProjectNodeEdge{
					{From: "intake", To: "build"},
					{From: "intake", To: "verify", Condition: &configmodel.ProjectNodeCondition{FieldID: "extended", Equals: json.RawMessage("true")}},
					{From: "intake", To: "quick", Otherwise: true},
					{From: "build", To: "ship"},
					{From: "verify", To: "ship"},
					{From: "quick", To: "ship"},
				},
			},
		}},
		Forms: []configmodel.ProjectForm{
			{ID: "routing-form", Key: "routing-form", Name: "选择验证路径", TypeID: "delivery", Context: "transition", Fields: []configmodel.ProjectFormField{{FieldID: "extended", Required: true}}},
			{ID: "verification-form", Key: "verification-form", Name: "提交验证记录", TypeID: "delivery", Context: "transition", Fields: []configmodel.ProjectFormField{{FieldID: "evidence", Required: true}}},
		},
	}
	project, err := createDefinedProject(ctx, definitions, adminActor, configmodel.CreateProjectInput{
		Name: "节假日排期项目", SpaceID: space.ID,
	}, def)
	if err != nil {
		t.Fatal(err)
	}

	root, err := createAPITestRecord(t, newWorkItemTestService(db), ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "国庆交付需求",
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	task, err := createAPITestRecord(t, newWorkItemTestService(db), ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "work-task", OwnerID: root.ID, Title: "跨国庆任务",
	}, "")
	if err != nil {
		t.Fatal(err)
	}

	// Working days in CN 2026: 09-29 (Tue), 09-30 (Wed), [10-01..10-07 National Day rest],
	// 10-08 (Thu), 10-09 (Fri), 10-10 (Sat comp workday) => ends 2026-10-10.
	adminSubject, err := admin.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	adminPlanningActor := planningbiz.Actor{Subject: adminSubject}
	scheduleInput := planningbiz.RecordPlanScheduleInput{
		AnchorDate: "2026-09-29",
		Direction:  "forward",
		Durations: []planningbiz.RecordPlanScheduleDuration{
			{RowID: "record:" + task.ID, Workdays: 5},
		},
	}
	preview, err := planningSvc.PreviewRecordPlanSchedule(ctx, adminPlanningActor, project.ID, root.ID, scheduleInput)
	if err != nil {
		t.Fatal(err)
	}
	var taskItem *planning.RecordPlanScheduleItem
	for i := range preview.Items {
		if preview.Items[i].RowID == "record:"+task.ID {
			taskItem = &preview.Items[i]
			break
		}
	}
	if taskItem == nil || taskItem.Schedule.StartDate != "2026-09-29" || taskItem.Schedule.DueDate != "2026-10-10" {
		t.Fatalf("expected 5 workdays across CN National Day to span 2026-09-29..2026-10-10, got %+v", taskItem)
	}
	if _, err := planningSvc.ApplyRecordPlanSchedule(ctx, adminPlanningActor, project.ID, root.ID, planningbiz.ApplyRecordPlanScheduleInput{
		RecordPlanScheduleInput: scheduleInput,
		PreviewHash:             preview.PreviewHash,
	}); err != nil {
		t.Fatal(err)
	}

	// Mutating regional holiday data afterwards through planning domain service
	// does NOT auto-reschedule existing records.
	if _, err := planningSvc.OperatorImportHolidayCalendar(ctx, "CN", 2026, planningbiz.ReplaceHolidayCalendarInput{Days: []planningbiz.HolidayCalendarDay{}}); err != nil {
		t.Fatal(err)
	}
	after, err := newWorkItemTestService(db).Record(ctx, workItemActorForAPITest(t, admin), project.ID, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Schedule == nil || after.Schedule.StartDate != "2026-09-29" || after.Schedule.DueDate != "2026-10-10" {
		t.Fatalf("existing schedule changed after holiday update: %+v", after.Schedule)
	}
}

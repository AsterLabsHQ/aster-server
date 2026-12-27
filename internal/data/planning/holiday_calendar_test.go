package planning_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
)

func TestBuiltinHolidayCalendarsAreValid(t *testing.T) {
	entries, err := os.ReadDir("builtin_holidays")
	if err != nil {
		t.Fatalf("read builtin holidays: %v", err)
	}
	found := map[string]bool{}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		raw, err := os.ReadFile("builtin_holidays/" + entry.Name())
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		var doc planningbiz.HolidayCalendar
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("parse %s: %v", entry.Name(), err)
		}
		region, year, days, err := planningbiz.NormalizeHolidayCalendarInput(doc.Region, doc.Year, planningbiz.ReplaceHolidayCalendarInput{Days: doc.Days})
		if err != nil {
			t.Fatalf("validate %s: %v", entry.Name(), err)
		}
		if len(days) == 0 {
			t.Fatalf("%s has no holiday days", entry.Name())
		}
		found[entry.Name()] = true
		if region != "CN" || (year != 2026 && year != 2027) {
			t.Errorf("unexpected builtin holiday calendar %s: %s %d", entry.Name(), region, year)
		}
	}
	for _, required := range []string{"CN-2026.json", "CN-2027.json"} {
		if !found[required] {
			t.Errorf("missing builtin holiday file %s", required)
		}
	}

	// Verify CN-2027 against State Council Notice (2026) No. 10.
	raw2027, err := os.ReadFile("builtin_holidays/CN-2027.json")
	if err != nil {
		t.Fatalf("read CN-2027.json: %v", err)
	}
	var doc2027 planningbiz.HolidayCalendar
	if err := json.Unmarshal(raw2027, &doc2027); err != nil {
		t.Fatalf("parse CN-2027.json: %v", err)
	}
	byDate2027 := make(map[string]planningbiz.HolidayCalendarDay, len(doc2027.Days))
	for _, day := range doc2027.Days {
		byDate2027[day.Date] = day
	}
	if len(doc2027.Days) != 34 {
		t.Fatalf("CN-2027 should have 34 entries per official notice, got %d", len(doc2027.Days))
	}
	if d, ok := byDate2027["2027-02-13"]; !ok || d.Working || d.Name != "春节" {
		t.Fatalf("CN-2027 missing Spring Festival day 2027-02-13: %+v", d)
	}
	if d, ok := byDate2027["2027-06-09"]; !ok || d.Working || d.Name != "端午节" {
		t.Fatalf("CN-2027 missing Dragon Boat day 2027-06-09: %+v", d)
	}
	for _, absent := range []string{"2027-06-06", "2027-06-10", "2027-06-11"} {
		if d, ok := byDate2027[absent]; ok {
			t.Fatalf("CN-2027 must not include %s per official notice, got %+v", absent, d)
		}
	}
}

func TestNormalizeHolidayCalendarInputValidation(t *testing.T) {
	validDay := planningbiz.HolidayCalendarDay{Date: "2028-01-01", Working: false, Name: "元旦"}
	region, year, days, err := planningbiz.NormalizeHolidayCalendarInput(" CN-HK ", 2028, planningbiz.ReplaceHolidayCalendarInput{
		Days: []planningbiz.HolidayCalendarDay{
			{Date: "2028-10-01", Working: false, Name: " 国庆节 "},
			validDay,
		},
	})
	if err != nil {
		t.Fatalf("valid input rejected: %v", err)
	}
	if region != "CN-HK" || year != 2028 || len(days) != 2 || days[0].Date != "2028-01-01" || days[1].Name != "国庆节" {
		t.Fatalf("unexpected normalized output: %s %d %+v", region, year, days)
	}

	cases := []struct {
		name     string
		region   string
		year     int
		days     []planningbiz.HolidayCalendarDay
		wantCode string
	}{
		{"lowercase region", "cn", 2028, []planningbiz.HolidayCalendarDay{validDay}, errs.CodeInvalidHolidayRegion},
		{"year too low", "CN", 1969, []planningbiz.HolidayCalendarDay{validDay}, errs.CodeInvalidHolidayYear},
		{"year too high", "CN", 2101, []planningbiz.HolidayCalendarDay{validDay}, errs.CodeInvalidHolidayYear},
		{"cross-year date", "CN", 2028, []planningbiz.HolidayCalendarDay{{Date: "2027-12-31", Name: "跨年"}}, errs.CodeInvalidHolidayCalendar},
		{"invalid date", "CN", 2028, []planningbiz.HolidayCalendarDay{{Date: "2028-02-30", Name: "无效"}}, errs.CodeInvalidHolidayCalendar},
		{"empty name", "CN", 2028, []planningbiz.HolidayCalendarDay{{Date: "2028-01-01", Name: "  "}}, errs.CodeInvalidHolidayCalendar},
		{"duplicate date", "CN", 2028, []planningbiz.HolidayCalendarDay{validDay, {Date: "2028-01-01", Working: true, Name: "重复"}}, errs.CodeDuplicateHolidayDate},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, err := planningbiz.NormalizeHolidayCalendarInput(tc.region, tc.year, planningbiz.ReplaceHolidayCalendarInput{Days: tc.days})
			domainErr, ok := errs.As(err)
			if !ok || domainErr.Status != http.StatusBadRequest || domainErr.Code != tc.wantCode {
				t.Fatalf("got err=%v, want 400 %s", err, tc.wantCode)
			}
		})
	}
}

func openPlanningTestDB(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable planning PostgreSQL integration tests")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse ONES_TEST_DATABASE_URL: %v", err)
	}
	admin := stdlib.OpenDB(*cfg.Copy())
	t.Cleanup(func() { _ = admin.Close() })

	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS extensions; CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA extensions`); err != nil {
		t.Fatalf("ensure pg_trgm extension: %v", err)
	}

	schema := pgx.Identifier{"ones_plan_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create temp schema: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanupCtx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE"); err != nil {
			t.Errorf("drop temp schema: %v", err)
		}
	})

	scoped := cfg.Copy()
	if scoped.RuntimeParams == nil {
		scoped.RuntimeParams = make(map[string]string)
	}
	scoped.RuntimeParams["search_path"] = schema + ",extensions,public"
	conn := stdlib.OpenDB(*scoped)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func requireDomainError(t *testing.T, err error, status int, code string) {
	t.Helper()
	got, ok := errs.As(err)
	if !ok || got.Status != status || got.Code != code {
		t.Fatalf("got error %v, want status=%d code=%q", err, status, code)
	}
}

func TestHolidayCalendarMigrationContractCRUDRBACAndSnapshotOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	conn := openPlanningTestDB(t, ctx)

	// The seed, baseline and ledger must roll back together.
	err := platformschema.Migrate(ctx, conn, func(ctx context.Context, tx *sql.Tx) error {
		if err := planning.SeedBuiltinHolidayCalendars(ctx, tx); err != nil {
			return err
		}
		return errs.Conflict("injected_seed_failure", "force migration rollback")
	})
	requireDomainError(t, err, http.StatusConflict, "injected_seed_failure")
	var empty bool
	if err := conn.QueryRowContext(ctx, `SELECT NOT EXISTS (
    SELECT FROM pg_class WHERE relnamespace=current_schema()::regnamespace
    UNION ALL SELECT FROM pg_proc WHERE pronamespace=current_schema()::regnamespace
 )`).Scan(&empty); err != nil {
		t.Fatal(err)
	}
	if !empty {
		t.Fatal("the failed seed left schema objects behind")
	}

	// Retry in the same schema and verify both embedded calendars.
	if err := platformschema.Migrate(ctx, conn, planning.SeedBuiltinHolidayCalendars); err != nil {
		t.Fatalf("initial migration with seed failed: %v", err)
	}

	// Seed tenant readers in the isolated schema. Platform administration uses its actual account entry points.
	tenantID := "tenant-plan"
	if _, err := conn.ExecContext(ctx, `INSERT INTO tenants (id, slug, name) VALUES ($1, $1, 'Planning Tenant')`, tenantID); err != nil {
		t.Fatal(err)
	}
	createMember := func(memberID string, tenantAdmin bool) authz.Subject {
		t.Helper()
		userID, err := platformid.NewString()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO users (id, name, status) VALUES ($1::uuid, $2, 'active')`, userID, memberID); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id, id, user_id, name, kind) VALUES ($1, $2, $3::uuid, $2, 'human')`, tenantID, memberID, userID); err != nil {
			t.Fatal(err)
		}
		if tenantAdmin {
			if _, err := conn.ExecContext(ctx, `INSERT INTO tenant_admins (tenant_id, member_id, role) VALUES ($1, $2, 'owner')`, tenantID, memberID); err != nil {
				t.Fatal(err)
			}
		}
		sub, err := authz.NewMemberSubject(tenantID, memberID)
		if err != nil {
			t.Fatal(err)
		}
		return sub
	}

	ordinary := createMember("member-ordinary", false)
	tenantAdmin := createMember("member-tenant-admin", true)
	installation, err := authz.NewInstallationSubject(tenantID, "app-1", "inst-1")
	if err != nil {
		t.Fatal(err)
	}

	txMgr := platformdb.NewTxManager(conn)
	identities := identityfixture.New(conn)
	svc := planning.NewHolidayCalendarService(txMgr, identities.RequirePlatformAdminSessionTx)
	platformAdmin, err := identities.CreatePlatformAdmin(ctx, "holiday-calendar-platform@example.test", "Calendar administrator")
	if err != nil {
		t.Fatal(err)
	}
	const password = "calendar administrator test password"
	platformSession, err := identities.CompleteAccountPasswordSetup(ctx, platformAdmin.Setup.Token, password)
	if err != nil {
		t.Fatal(err)
	}
	platformWrite := planningbiz.NewCalendarSession(platformSession.Token)

	var ordinaryID uuid.UUID
	if err := conn.QueryRowContext(ctx, `SELECT user_id FROM tenant_members WHERE (tenant_id,id)=($1,$2)`,
		tenantID, ordinary.MemberID()).Scan(&ordinaryID); err != nil {
		t.Fatal(err)
	}
	const ordinaryContact = "holiday-calendar-ordinary@example.test"
	if err := identities.SetAccountContact(ctx, ordinaryID, "email", ordinaryContact); err != nil {
		t.Fatal(err)
	}
	ordinarySetup, err := identities.OperatorPersonalPasswordSetup(ctx, "email", ordinaryContact)
	if err != nil {
		t.Fatal(err)
	}
	ordinarySession, err := identities.CompleteAccountPasswordSetup(ctx, ordinarySetup.Token, password)
	if err != nil {
		t.Fatal(err)
	}

	// Built-in calendars are readable by ordinary tenant members; installations are denied.
	summaries, err := svc.ListHolidayCalendars(ctx, ordinary)
	if err != nil || len(summaries) < 2 {
		t.Fatalf("ListHolidayCalendars = (%+v, %v)", summaries, err)
	}
	if _, err := svc.ListHolidayCalendars(ctx, tenantAdmin); err != nil {
		t.Fatal(err)
	}
	_, err = svc.ListHolidayCalendars(ctx, installation)
	requireDomainError(t, err, http.StatusForbidden, errs.CodeApplicationOperationDenied)

	cn2026, err := svc.HolidayCalendar(ctx, ordinary, "CN", 2026)
	if err != nil || cn2026.Revision != 1 || len(cn2026.Days) == 0 {
		t.Fatalf("HolidayCalendar(CN, 2026) = (%+v, %v)", cn2026, err)
	}

	// Non-platform admins cannot replace or delete.
	sample := planningbiz.ReplaceHolidayCalendarInput{Days: []planningbiz.HolidayCalendarDay{
		{Date: "2028-01-01", Working: false, Name: "元旦"},
	}}
	for _, denied := range []planningbiz.CalendarSession{{}, planningbiz.NewCalendarSession(ordinarySession.Token)} {
		_, err = svc.ReplaceHolidayCalendar(ctx, denied, "US", 2028, sample)
		requireDomainError(t, err, http.StatusForbidden, errs.CodePlatformAdminRequired)
		err = svc.DeleteHolidayCalendar(ctx, denied, "CN", 2026)
		requireDomainError(t, err, http.StatusForbidden, errs.CodePlatformAdminRequired)
	}

	// Platform admin can create, replace (bumping revision), and delete; CLI operator import works too.
	created, err := svc.ReplaceHolidayCalendar(ctx, platformWrite, "US", 2026, planningbiz.ReplaceHolidayCalendarInput{Days: []planningbiz.HolidayCalendarDay{
		{Date: "2026-07-04", Working: false, Name: "Independence Day"},
		{Date: "2026-01-01", Working: false, Name: "New Year's Day"},
	}})
	if err != nil || created.Revision != 1 || len(created.Days) != 2 || created.Days[0].Date != "2026-01-01" {
		t.Fatalf("ReplaceHolidayCalendar create = (%+v, %v)", created, err)
	}
	replaced, err := svc.ReplaceHolidayCalendar(ctx, platformWrite, "US", 2026, planningbiz.ReplaceHolidayCalendarInput{Days: []planningbiz.HolidayCalendarDay{
		{Date: "2026-01-01", Working: false, Name: "New Year's Day"},
	}})
	if err != nil || replaced.Revision != 2 || len(replaced.Days) != 1 {
		t.Fatalf("ReplaceHolidayCalendar update = (%+v, %v)", replaced, err)
	}

	// M3: Re-running migration skips existing CN 2026 without bumping revision or overwriting edits.
	if err := platformschema.Migrate(ctx, conn, planning.SeedBuiltinHolidayCalendars); err != nil {
		t.Fatalf("repeat migration failed: %v", err)
	}
	stillCN2026, err := svc.HolidayCalendar(ctx, ordinary, "CN", 2026)
	if err != nil || stillCN2026.Revision != 1 {
		t.Fatalf("repeat migration altered CN 2026: %+v, %v", stillCN2026, err)
	}

	// Operator CLI import updates revision without needing a user subject.
	imported, err := svc.OperatorImportHolidayCalendar(ctx, "US", 2026, planningbiz.ReplaceHolidayCalendarInput{Days: []planningbiz.HolidayCalendarDay{
		{Date: "2026-12-25", Working: false, Name: "Christmas Day"},
	}})
	if err != nil || imported.Revision != 3 || len(imported.Days) != 1 || imported.Days[0].Date != "2026-12-25" {
		t.Fatalf("OperatorImportHolidayCalendar = (%+v, %v)", imported, err)
	}

	// M3: LoadRegionalHolidayLookupTx reuses caller's repeatable-read transaction snapshot.
	if err := txMgr.ReadOnly(ctx, func(tx *sql.Tx) error {
		before, err := planning.LoadRegionalHolidayLookupTx(ctx, tx, "US")
		if err != nil {
			return err
		}
		xmas, _ := time.Parse(time.DateOnly, "2026-12-25")
		if !before.HasYear(2026) {
			t.Fatalf("snapshot lookup missing US 2026")
		}
		if entry, ok := before.Find(planningbiz.WorkCalendarDayNumber(xmas)); !ok || entry.Name != "Christmas Day" {
			t.Fatalf("snapshot lookup missing Christmas Day: %+v %t", entry, ok)
		}
		// Delete US 2026 in a concurrent committed transaction; active repeatable-read snapshot must NOT see deletion.
		if err := svc.DeleteHolidayCalendar(ctx, platformWrite, "US", 2026); err != nil {
			return err
		}
		after, err := planning.LoadRegionalHolidayLookupTx(ctx, tx, "US")
		if err != nil {
			return err
		}
		if !after.HasYear(2026) {
			t.Fatalf("LoadRegionalHolidayLookupTx broke caller repeatable-read snapshot")
		}
		return nil
	}); err != nil {
		t.Fatalf("snapshot consistency check failed: %v", err)
	}

	// Deleting already-deleted US 2026 returns 404 holiday_calendar_not_found.
	err = svc.DeleteHolidayCalendar(ctx, platformWrite, "US", 2026)
	requireDomainError(t, err, http.StatusNotFound, errs.CodeHolidayCalendarNotFound)
}

package planning_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
)

func TestPlanningGovernanceAndWorkTimeOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	conn := openPlanningTestDB(t, ctx)
	if err := platformschema.Migrate(ctx, conn, planning.SeedBuiltinHolidayCalendars); err != nil {
		t.Fatalf("migrate planning test db: %v", err)
	}

	const tenantID = "tenant-gov"
	if _, err := conn.ExecContext(ctx, `INSERT INTO tenants (id, slug, name) VALUES ($1, $1, 'Governance Tenant')`, tenantID); err != nil {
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

	admin := createMember("admin-member", true)
	author := createMember("author-member", false)
	outsider := createMember("outsider-member", false)

	const spaceID = "space-gov"
	const projectID = "project-gov"
	recordID, err := platformid.NewString()
	if err != nil {
		t.Fatal(err)
	}
	deptID, err := platformid.NewString()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := conn.ExecContext(ctx, `INSERT INTO spaces (tenant_id, id, name) VALUES ($1, $2, 'Delivery Space')`, tenantID, spaceID); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"admin-member", "author-member"} {
		if _, err := conn.ExecContext(ctx, `INSERT INTO space_members (tenant_id, space_id, member_id, role) VALUES ($1, $2, $3, 'member')`, tenantID, spaceID, m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO tenant_organization_directories (tenant_id, revision) VALUES ($1, 1)`, tenantID); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO tenant_departments (tenant_id, id, department_key, name, active) VALUES ($1, $2, 'platform-eng', 'Platform Engineering', true)`, tenantID, deptID); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO tenant_department_ancestors (tenant_id, ancestor_id, descendant_id) VALUES ($1, $2, $2)`, tenantID, deptID); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO tenant_department_members (tenant_id, department_id, member_id) VALUES ($1, $2, $3)`, tenantID, deptID, "author-member"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO projects (tenant_id, id, space_id, name) VALUES ($1, $2, $3, 'Planning Project')`, tenantID, projectID, spaceID); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition) VALUES ($1, $2, 1, '{}'::jsonb, '{}'::jsonb)`, tenantID, projectID); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `UPDATE projects SET current_config_revision = 1 WHERE tenant_id = $1 AND id = $2`, tenantID, projectID); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO project_members (tenant_id, project_id, member_id, role) VALUES ($1, $2, 'admin-member', 'admin'), ($1, $2, 'author-member', 'editor')`, tenantID, projectID); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO entity_types (tenant_id, project_id, id, key, name) VALUES ($1, $2, 'task', 'task', 'Task')`, tenantID, projectID); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot) VALUES ($1, $2, 1, 'task', '', '{"initialStatusId":"todo","statuses":[{"id":"todo","name":"Todo","category":"todo"}],"transitions":[]}'::jsonb)`, tenantID, projectID); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, config_revision, flow_key, created_by_member_id) VALUES ($1, $2, $3, 'task', 'Implement domain slice', 'todo', 1, '', 'admin-member')`, tenantID, projectID, recordID); err != nil {
		t.Fatal(err)
	}

	var outboxEvents []string
	svc := planning.NewService(platformdb.NewTxManager(conn), planning.WorkTimeCollaborators{
		AuthorizeRecordRead: func(ctx context.Context, tx *sql.Tx, subject authz.Subject, pID, rID string) error {
			if pID != projectID || rID != recordID || subject.MemberID() == "outsider-member" {
				return errs.NotFound("record_not_found", "not found")
			}
			return nil
		},
		AuthorizeSummaryRead: func(ctx context.Context, tx *sql.Tx, subject authz.Subject, pID, rID, _ string) (string, error) {
			if pID != projectID || rID != recordID || subject.MemberID() == "outsider-member" {
				return "", errs.NotFound("record_not_found", "not found")
			}
			return "task", nil
		},
		ReadableSummaryNodes: func(_ context.Context, _ *sql.Tx, _ authz.Subject, _, _ string, nodes []planningmodel.WorkTimeNode) ([]bool, error) {
			return make([]bool, len(nodes)), nil
		},
		AuthorizeWrite: func(ctx context.Context, tx *sql.Tx, subject authz.Subject, pID, rID string) (func(context.Context, string) error, error) {
			if pID != projectID || rID != recordID || subject.MemberID() == "outsider-member" {
				return nil, errs.NotFound("record_not_found", "not found")
			}
			return func(context.Context, string) error { return nil }, nil
		},
		LookupIdempotency: func(ctx context.Context, tx *sql.Tx, subject authz.Subject, pID, key string, digest [sha256.Size]byte) ([]byte, bool, error) {
			var hash, resp []byte
			err := tx.QueryRowContext(ctx, `SELECT request_hash, response FROM idempotency_keys
				WHERE tenant_id=$1 AND project_id=$2 AND operation='create_work_time_entry' AND key=$3 AND member_id=$4 AND record_id IS NULL`,
				subject.TenantID(), pID, key, subject.MemberID()).Scan(&hash, &resp)
			if err == sql.ErrNoRows {
				return nil, false, nil
			}
			if err != nil {
				return nil, false, err
			}
			if !bytes.Equal(hash, digest[:]) {
				return nil, false, errs.Conflict("idempotency_conflict", "conflict")
			}
			return resp, true, nil
		},
		SaveIdempotency: func(ctx context.Context, tx *sql.Tx, subject authz.Subject, pID, key string, digest [sha256.Size]byte, response any) error {
			raw, err := json.Marshal(response)
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO idempotency_keys (tenant_id, project_id, operation, key, member_id, request_hash, response)
				VALUES ($1, $2, 'create_work_time_entry', $3, $4, $5, $6::jsonb)`,
				subject.TenantID(), pID, key, subject.MemberID(), digest[:], string(raw))
			return err
		},
		AppendWorkTimeEntryOutbox: func(_ context.Context, _ *sql.Tx, _ authz.Subject, _, _, _, entryID string, _ int64, eventType string) error {
			outboxEvents = append(outboxEvents, eventType+":"+entryID)
			return nil
		},
	})

	// 1. Tenant Work Calendar + direct regional holiday linkage
	baseCal, err := svc.TenantWorkCalendar(ctx, author)
	if err != nil || baseCal.Revision != 0 || baseCal.CanEdit {
		t.Fatalf("unexpected baseline calendar: %+v, err=%v", baseCal, err)
	}
	dailyLimit := 180
	_, err = svc.UpdateTenantWorkCalendar(ctx, author, "req-1", planningbiz.TenantWorkCalendar{StandardDailyMinutes: 480, WorkingWeekdays: []int{1, 2, 3, 4, 5}})
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")

	publishedCal, err := svc.UpdateTenantWorkCalendar(ctx, admin, "req-cal-1", planningbiz.TenantWorkCalendar{
		Revision:                  0,
		WorkingWeekdays:           []int{1, 2, 3, 4, 5},
		HolidayRegion:             "CN",
		StandardDailyMinutes:      480,
		DailyWorkTimeLimitMinutes: &dailyLimit,
		Rules:                     []planningbiz.WorkCalendarRule{{Date: "2026-10-01", Working: true}},
	})
	if err != nil || publishedCal.Revision != 1 || !publishedCal.CanEdit {
		t.Fatalf("publish work calendar failed: %+v, err=%v", publishedCal, err)
	}
	preview, err := svc.PreviewTenantWorkCalendar(ctx, author, planningbiz.WorkCalendarPreviewInput{
		StartDate: "2026-10-01",
		EndDate:   "2026-10-02",
	})
	if err != nil || len(preview.Days) != 2 || !preview.Days[0].Working || preview.Days[0].Source != "rule" ||
		preview.Days[1].Working || preview.Days[1].Source != "holiday" {
		t.Fatalf("unexpected holiday-linked preview: %+v, err=%v", preview, err)
	}

	// 2. Planning Teams + department/space visibility + audit event persistence
	team, err := svc.CreatePlanningTeam(ctx, admin, "req-team-1", planningbiz.CreatePlanningTeamInput{
		Name:          "Backend Governance",
		Visibility:    "members",
		DepartmentIDs: []string{deptID},
		SpaceIDs:      []string{spaceID},
	})
	if err != nil || team.Revision != 1 || !slices.Equal(team.DepartmentIDs, []string{deptID}) {
		t.Fatalf("create planning team failed: %+v, err=%v", team, err)
	}
	visibleToAuthor, err := svc.PlanningTeams(ctx, author, spaceID)
	if err != nil || len(visibleToAuthor) != 1 || visibleToAuthor[0].ID != team.ID {
		t.Fatalf("department member did not discover members-scoped team: %+v, err=%v", visibleToAuthor, err)
	}
	_, err = svc.PlanningTeams(ctx, outsider, spaceID)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")

	updatedTeam, err := svc.UpdatePlanningTeam(ctx, admin, "req-team-2", team.ID, planningbiz.UpdatePlanningTeamInput{
		Name:          "Backend Governance V2",
		Visibility:    "spaces",
		DepartmentIDs: []string{deptID},
		SpaceIDs:      []string{spaceID},
		Active:        true,
		Revision:      1,
	})
	if err != nil || updatedTeam.Revision != 2 || updatedTeam.Visibility != "spaces" {
		t.Fatalf("update planning team failed: %+v, err=%v", updatedTeam, err)
	}
	var teamEventCount int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM tenant_planning_team_events WHERE tenant_id=$1 AND team_id=$2::uuid`, tenantID, team.ID).Scan(&teamEventCount); err != nil || teamEventCount != 2 {
		t.Fatalf("expected 2 planning team audit events, got %d (err=%v)", teamEventCount, err)
	}

	// 3. Work Time Entries: idempotency, daily limit, update, summary, MyWorkTime, void
	createdEntry, err := svc.CreateWorkTimeEntry(ctx, author, "req-wt-1", projectID, recordID, planningbiz.CreateWorkTimeEntryInput{
		WorkDate:    "2026-10-08",
		Minutes:     120,
		Description: "  First block  ",
	}, "idem-1")
	if err != nil || createdEntry.Minutes != 120 || createdEntry.Description != "First block" {
		t.Fatalf("create work time entry failed: %+v, err=%v", createdEntry, err)
	}
	replayedEntry, err := svc.CreateWorkTimeEntry(ctx, author, "req-wt-2", projectID, recordID, planningbiz.CreateWorkTimeEntryInput{
		WorkDate:    "2026-10-08",
		Minutes:     120,
		Description: "First block",
	}, "idem-1")
	if err != nil || replayedEntry.ID != createdEntry.ID {
		t.Fatalf("idempotent replay mismatch: %+v, err=%v", replayedEntry, err)
	}
	_, err = svc.CreateWorkTimeEntry(ctx, author, "req-wt-3", projectID, recordID, planningbiz.CreateWorkTimeEntryInput{
		WorkDate: "2026-10-08",
		Minutes:  90,
	}, "idem-1")
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")

	// Exceeds 180 min daily limit (120 + 90 = 210 > 180)
	_, err = svc.CreateWorkTimeEntry(ctx, author, "req-wt-4", projectID, recordID, planningbiz.CreateWorkTimeEntryInput{
		WorkDate: "2026-10-08",
		Minutes:  90,
	}, "idem-over-limit")
	requireDomainError(t, err, http.StatusConflict, "work_time_daily_limit_exceeded")

	updatedEntry, err := svc.UpdateWorkTimeEntry(ctx, author, "req-wt-5", projectID, recordID, createdEntry.ID, planningbiz.UpdateWorkTimeEntryInput{
		Revision:    1,
		WorkDate:    "2026-10-08",
		Minutes:     150,
		Description: "Adjusted block",
	})
	if err != nil || updatedEntry.Revision != 2 || updatedEntry.Minutes != 150 {
		t.Fatalf("update work time entry failed: %+v, err=%v", updatedEntry, err)
	}

	summary, err := svc.WorkTimeSummary(ctx, admin, projectID, recordID, planningbiz.WorkTimeSummaryInput{GroupBy: "member_date"})
	if err != nil || summary.TotalMinutes != 150 || summary.EntryCount != 1 || len(summary.Groups) != 1 {
		t.Fatalf("work time summary mismatch: %+v, err=%v", summary, err)
	}

	overview, err := svc.MyWorkTime(ctx, author, planningbiz.WorkTimeEntryListInput{StartDate: "2026-10-08", EndDate: "2026-10-08"})
	if err != nil || overview.TotalActualMinutes != 150 || overview.TotalStandardMinutes != 480 || len(overview.Items) != 1 {
		t.Fatalf("my work time overview mismatch: %+v, err=%v", overview, err)
	}

	voided, err := svc.VoidWorkTimeEntry(ctx, author, "req-wt-6", projectID, recordID, createdEntry.ID, updatedEntry.Revision)
	if err != nil || voided.Revision != 3 || voided.VoidedAt == nil {
		t.Fatalf("void work time entry failed: %+v, err=%v", voided, err)
	}
	listed, err := svc.ListWorkTimeEntries(ctx, author, projectID, recordID, planningbiz.WorkTimeEntryListInput{})
	if err != nil || len(listed.Items) != 0 {
		t.Fatalf("voided entry still listed: %+v, err=%v", listed, err)
	}
	if len(outboxEvents) != 3 {
		t.Fatalf("expected 3 outbox events (created, updated, voided), got %v", outboxEvents)
	}
}

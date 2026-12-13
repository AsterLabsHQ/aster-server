package identity_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
)

func TestOrganizationDirectoryReplaceOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openIdentityTestDB(t, ctx)
	service := identity.NewService(platformdb.NewTxManager(db))
	const tenantID, otherTenantID = "org-directory", "org-other-tenant"
	const adminID, workerID, managerID = "directory-admin", "worker", "manager"
	seedIdentityTenant(t, ctx, db, tenantID)
	seedIdentityTenant(t, ctx, db, otherTenantID)
	admin := seedIdentityMember(t, ctx, db, tenantID, adminID, true)
	worker := seedIdentityMember(t, ctx, db, tenantID, workerID, false)
	seedIdentityMember(t, ctx, db, tenantID, managerID, false)
	foreign := seedIdentityMember(t, ctx, db, otherTenantID, "foreign-member", false)

	empty, err := service.OrganizationDirectory(ctx, admin)
	mustIdentity(t, err)
	if empty.Revision != 0 || empty.Departments == nil || empty.ReportingLines == nil || len(empty.Departments)+len(empty.ReportingLines) != 0 {
		t.Fatalf("initial directory: %+v", empty)
	}
	_, err = service.OrganizationDirectory(ctx, worker)
	requireIdentityError(t, err, http.StatusForbidden, "tenant_admin_required")

	reporting := []identitybiz.OrganizationReportingLine{{MemberID: workerID, ManagerID: managerID}}
	input := identitybiz.OrganizationDirectoryInput{
		Departments: []identitybiz.OrganizationDepartmentInput{
			{Key: "review-west", Name: "西区审核组", ParentKey: "review", Active: true, MemberIDs: []string{workerID, managerID}},
			{Key: "review", Name: "审核部", Active: true},
		},
		ReportingLines: &reporting,
	}
	const requestID = "publish-directory"
	current, err := service.ReplaceOrganizationDirectory(ctx, admin, requestID, input)
	mustIdentity(t, err)
	if current.Revision != 1 || len(current.Departments) != 2 || current.Departments[0].Key != "review" ||
		current.Departments[0].MemberIDs == nil || !slices.Equal(current.Departments[1].MemberIDs, []string{managerID, workerID}) ||
		!slices.Equal(current.ReportingLines, reporting) {
		t.Fatalf("published directory: %+v", current)
	}
	parentID, childID := current.Departments[0].ID, current.Departments[1].ID
	if !platformid.IsValidUUIDv7(parentID) || !platformid.IsValidUUIDv7(childID) || parentID == childID {
		t.Fatalf("unexpected department IDs: %q, %q", parentID, childID)
	}
	var ancestorPresent bool
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_department_ancestors
		WHERE (tenant_id, ancestor_id, descendant_id) = ($1,$2,$3))`, tenantID, parentID, childID).Scan(&ancestorPresent))
	if !ancestorPresent {
		t.Fatal("child ancestry was not published")
	}

	input.Revision = current.Revision
	input.ReportingLines = nil
	unchanged, err := service.ReplaceOrganizationDirectory(ctx, admin, "unchanged", input)
	mustIdentity(t, err)
	if !reflect.DeepEqual(current, unchanged) {
		t.Fatalf("no-op changed revision, IDs, or omitted reporting lines: %+v", unchanged)
	}
	stale := input
	stale.Revision = 0
	_, err = service.ReplaceOrganizationDirectory(ctx, admin, "stale", stale)
	requireIdentityError(t, err, http.StatusConflict, "stale_organization_directory_revision")
	cycle := []identitybiz.OrganizationReportingLine{
		{MemberID: workerID, ManagerID: managerID},
		{MemberID: managerID, ManagerID: workerID},
	}
	invalid := input
	invalid.ReportingLines = &cycle
	_, err = service.ReplaceOrganizationDirectory(ctx, admin, "invalid", invalid)
	requireIdentityError(t, err, http.StatusBadRequest, "invalid_organization_reporting_lines")
	foreignReporting := []identitybiz.OrganizationReportingLine{{MemberID: workerID, ManagerID: foreign.MemberID()}}
	invalid.ReportingLines = &foreignReporting
	_, err = service.ReplaceOrganizationDirectory(ctx, admin, "foreign", invalid)
	requireIdentityError(t, err, http.StatusBadRequest, "invalid_organization_reporting_lines")

	const groupID = "directory-bound-group"
	execIdentity(t, ctx, db, `INSERT INTO tenant_permission_groups (tenant_id,id,name) VALUES ($1,$2,'Directory test group')`, tenantID, groupID)
	execIdentity(t, ctx, db, `INSERT INTO tenant_permission_group_departments (tenant_id,group_id,department_id) VALUES ($1,$2,$3)`,
		tenantID, groupID, childID)
	remove := input
	remove.Departments = input.Departments[1:]
	_, err = service.ReplaceOrganizationDirectory(ctx, admin, "remove-bound", remove)
	requireIdentityError(t, err, http.StatusConflict, "organization_department_in_use")

	fresh, err := service.OrganizationDirectory(ctx, admin)
	mustIdentity(t, err)
	if !reflect.DeepEqual(fresh, current) {
		t.Fatalf("failed directory updates changed visible state: %+v", fresh)
	}
	var recordedRequest, recordedActor string
	var snapshot []byte
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT request_id,actor_member_id,snapshot
		FROM tenant_organization_directory_events WHERE tenant_id=$1 AND revision=$2`, tenantID, current.Revision).
		Scan(&recordedRequest, &recordedActor, &snapshot))
	var recorded identitybiz.OrganizationDirectory
	mustIdentity(t, json.Unmarshal(snapshot, &recorded))
	if recordedRequest != requestID || recordedActor != adminID || !reflect.DeepEqual(recorded, current) {
		t.Fatalf("directory audit did not match its publication: %s %s %+v", recordedRequest, recordedActor, recorded)
	}
}

type organizationGroupLockSpan struct{}

type organizationGroupLockTracer struct {
	contended chan struct{}
}

func (tracer organizationGroupLockTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if strings.Contains(query.SQL, "tenant_permission_group_departments") && strings.Contains(query.SQL, "NOWAIT") {
		return context.WithValue(ctx, organizationGroupLockSpan{}, true)
	}
	return ctx
}

func (tracer organizationGroupLockTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, result pgx.TraceQueryEndData) {
	var lockError *pgconn.PgError
	if ctx.Value(organizationGroupLockSpan{}) == true && errors.As(result.Err, &lockError) && lockError.Code == "55P03" {
		select {
		case tracer.contended <- struct{}{}:
		default:
		}
	}
}

func TestOrganizationDirectoryAvoidsGroupLockInversionOnPostgres(t *testing.T) {
	tracer := organizationGroupLockTracer{contended: make(chan struct{}, 1)}
	db := openIdentityTestDB(t, t.Context(), tracer)
	service := identity.NewService(platformdb.NewTxManager(db))
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const tenantID, adminID, memberID = "directory-contention", "admin", "reviewer"
	seedIdentityTenant(t, ctx, db, tenantID)
	admin := seedIdentityMember(t, ctx, db, tenantID, adminID, true)
	seedIdentityMember(t, ctx, db, tenantID, memberID, false)
	input := identitybiz.OrganizationDirectoryInput{Departments: []identitybiz.OrganizationDepartmentInput{
		{Key: "review", Name: "审核", Active: true, MemberIDs: []string{memberID}},
	}}
	directory, err := service.ReplaceOrganizationDirectory(ctx, admin, "initial", input)
	mustIdentity(t, err)

	departmentIDs := []string{directory.Departments[0].ID}
	first, err := service.CreateTenantPermissionGroup(ctx, admin, "first-group", identitybiz.CreateTenantPermissionGroupInput{
		Name: "First group", DepartmentIDs: &departmentIDs,
	})
	mustIdentity(t, err)
	second, err := service.CreateTenantPermissionGroup(ctx, admin, "second-group", identitybiz.CreateTenantPermissionGroupInput{
		Name: "Second group", DepartmentIDs: &departmentIDs,
	})
	mustIdentity(t, err)
	groups := []string{first.ID, second.ID}
	slices.Sort(groups)

	reader, err := db.BeginTx(ctx, nil)
	mustIdentity(t, err)
	defer reader.Rollback()
	lock := func(id string) {
		t.Helper()
		var found string
		mustIdentity(t, reader.QueryRowContext(ctx, `SELECT id FROM tenant_permission_groups
			WHERE (tenant_id,id)=($1,$2) FOR SHARE`, tenantID, id).Scan(&found))
	}
	// Authorization can hold the higher ID before checking the lower one.
	// The directory writer must roll back its ordered attempt to release the lower lock.
	lock(groups[1])
	input.Revision = directory.Revision
	input.Departments[0].MemberIDs = []string{}
	done := make(chan error, 1)
	go func() {
		_, err := service.ReplaceOrganizationDirectory(ctx, admin, "remove-membership", input)
		done <- err
	}()
	select {
	case <-tracer.contended:
	case err := <-done:
		t.Fatalf("directory write ended before its contended group lock: %v", err)
	case <-ctx.Done():
		t.Fatal("directory write never attempted the contended group lock")
	}
	lock(groups[0])
	mustIdentity(t, reader.Commit())
	select {
	case err := <-done:
		mustIdentity(t, err)
	case <-ctx.Done():
		t.Fatal("directory write did not retry after group locks were released")
	}
	var remaining int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT count(*) FROM tenant_permission_group_effective_members
		WHERE tenant_id=$1 AND group_id=ANY($2::text[]) AND member_id=$3`,
		tenantID, groups, memberID).Scan(&remaining))
	if remaining != 0 {
		t.Fatalf("permission membership survived directory revocation: %d groups", remaining)
	}
}

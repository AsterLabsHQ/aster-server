package identity_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
)

func TestIdentityTenantPermissionGroupTransactionsOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	conn := openIdentityTestDB(t, ctx)
	service := identity.NewService(platformdb.NewTxManager(conn))

	const tenantID, otherTenantID, spaceID = "group-tenant", "group-other", "group-space"
	const adminID, memberID = "owner", "contributor"
	const createRequestID, updateRequestID = "create-group-fixture", "update-group-fixture"
	seedIdentityTenant(t, ctx, conn, tenantID)
	seedIdentityTenant(t, ctx, conn, otherTenantID)
	admin := seedIdentityMember(t, ctx, conn, tenantID, adminID, true)
	member := seedIdentityMember(t, ctx, conn, tenantID, memberID, false)
	otherAdmin := seedIdentityMember(t, ctx, conn, otherTenantID, adminID, true)
	departmentID, err := platformid.NewString()
	mustIdentity(t, err)
	execIdentity(t, ctx, conn, `INSERT INTO tenant_organization_directories (tenant_id,revision) VALUES ($1,1)`, tenantID)
	execIdentity(t, ctx, conn, `INSERT INTO tenant_departments (tenant_id,id,department_key,name,active)
		VALUES ($1,$2,'engineering','Engineering',true)`, tenantID, departmentID)

	_, err = service.TenantPermissionGroups(ctx, member)
	requireIdentityError(t, err, http.StatusForbidden, "tenant_admin_required")
	input := identitybiz.CreateTenantPermissionGroupInput{
		Name: "  Release  ", MemberIDs: []string{adminID, memberID}, DepartmentIDs: &[]string{departmentID},
	}
	group, err := service.CreateTenantPermissionGroup(ctx, admin, createRequestID, input)
	mustIdentity(t, err)
	if group.ID == "" || group.Name != "Release" || group.Revision != 1 || !group.Active || group.SpaceID != "" ||
		!slices.Equal(group.MemberIDs, []string{memberID, adminID}) || !slices.Equal(group.DepartmentIDs, []string{departmentID}) {
		t.Fatalf("created group differs from normalized input: %+v", group)
	}
	_, err = service.CreateTenantPermissionGroup(ctx, admin, "duplicate-group-fixture", input)
	requireIdentityError(t, err, http.StatusConflict, "permission_group_name_conflict")
	_, err = service.TenantPermissionGroup(ctx, otherAdmin, group.ID)
	requireIdentityError(t, err, http.StatusNotFound, "permission_group_not_found")

	update := identitybiz.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: input.MemberIDs,
	}
	sameGroup, err := service.UpdateTenantPermissionGroup(ctx, admin, "no-op-group-fixture", group.ID, update)
	mustIdentity(t, err)
	if sameGroup.Revision != group.Revision || !slices.Equal(sameGroup.DepartmentIDs, group.DepartmentIDs) {
		t.Fatalf("a no-op changed revision or department selection: %+v", sameGroup)
	}
	update.Name = "Release managers"
	update.MemberIDs = []string{adminID}
	update.DepartmentIDs = &[]string{}
	update.Active = false
	updated, err := service.UpdateTenantPermissionGroup(ctx, admin, updateRequestID, group.ID, update)
	mustIdentity(t, err)
	_, err = service.UpdateTenantPermissionGroup(ctx, admin, "stale-group-fixture", group.ID, update)
	requireIdentityError(t, err, http.StatusConflict, "stale_permission_group_revision")
	loaded, err := service.TenantPermissionGroup(ctx, admin, group.ID)
	mustIdentity(t, err)
	if updated.Revision != 2 || loaded.TenantPermissionGroupSummary != updated.TenantPermissionGroupSummary || loaded.Active ||
		!slices.Equal(loaded.MemberIDs, update.MemberIDs) || len(loaded.DepartmentIDs) != 0 {
		t.Fatalf("updated group did not persist its revision and references: %+v", loaded)
	}
	var auditCount, expectedAuditCount int
	mustIdentity(t, conn.QueryRowContext(ctx, `SELECT count(*),
		count(*) FILTER (WHERE actor_member_id = $3 AND (
			(revision,event_type,request_id)=(1,'tenant.permission_group_created',$4) OR
			(revision,event_type,request_id)=(2,'tenant.permission_group_updated',$5)
		))
		FROM tenant_permission_group_events WHERE (tenant_id,group_id)=($1,$2)`,
		tenantID, group.ID, adminID, createRequestID, updateRequestID).Scan(&auditCount, &expectedAuditCount))
	if auditCount != 2 || expectedAuditCount != 2 {
		t.Fatalf("expected only the successful write audit events, got %d total, %d matching", auditCount, expectedAuditCount)
	}

	execIdentity(t, ctx, conn, `INSERT INTO spaces (tenant_id,id,name) VALUES ($1,$2,$2)`, tenantID, spaceID)
	execIdentity(t, ctx, conn, `INSERT INTO space_members (tenant_id,space_id,member_id,role)
		VALUES ($1,$2,$3,'admin')`, tenantID, spaceID, adminID)
	tx, err := conn.BeginTx(ctx, nil)
	mustIdentity(t, err)
	defer tx.Rollback()
	spaceScope, err := authz.NewSpaceContext(tx, admin, tenantID, spaceID, "space.manage")
	mustIdentity(t, err)
	tenantScope, err := authz.NewTenantContext(tx, admin, tenantID, "tenant.manage")
	mustIdentity(t, err)
	_, err = service.CreateSpacePermissionGroup(ctx, tenantScope, "wrong scope", nil, nil)
	if !errors.Is(err, authz.ErrInvalidContext) {
		t.Fatalf("creating a space group with a tenant context returned %v", err)
	}
	_, err = service.ReplaceSpacePermissionGroup(ctx, spaceScope, group, group.Name, group.Active, group.MemberIDs, nil)
	if !errors.Is(err, authz.ErrInvalidContext) {
		t.Fatalf("replacing a tenant group with a space context returned %v", err)
	}
	spaceGroup, err := service.CreateSpacePermissionGroup(ctx, spaceScope, "Space group", []string{adminID}, nil)
	mustIdentity(t, err)
	spaceUpdated, err := service.ReplaceSpacePermissionGroup(ctx, spaceScope, spaceGroup, "Space group v2", true, []string{adminID}, nil)
	mustIdentity(t, err)
	if spaceUpdated.SpaceID != spaceID || spaceUpdated.Revision != 2 {
		t.Fatalf("space mutation lost its scope or revision: %+v", spaceUpdated)
	}
	mustIdentity(t, tx.Rollback())
	var spaceCount int
	mustIdentity(t, conn.QueryRowContext(ctx, `SELECT count(*) FROM tenant_permission_groups
		WHERE (tenant_id,id)=($1,$2)`, tenantID, spaceUpdated.ID).Scan(&spaceCount))
	if spaceCount != 0 {
		t.Fatalf("space group mutation outlived the caller's rollback")
	}
	groups, err := service.TenantPermissionGroups(ctx, admin)
	mustIdentity(t, err)
	if len(groups) != 1 || groups[0] != updated.TenantPermissionGroupSummary {
		t.Fatalf("unexpected tenant permission groups: %+v", groups)
	}
}

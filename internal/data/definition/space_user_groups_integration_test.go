package definition_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestSpaceUserGroupDirectoryOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	spaces := repo.Definition
	tenantAdmin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	foreign := permissionGroupFixture(t, repo, tenantAdmin)
	admin := testworld.Actor{TenantID: tenantAdmin.TenantID, MemberID: "zhou", RequestID: "space-group-directory"}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	first, err := spaces.CreateSpace(ctx, definitionActorForTest(admin), "权限组空间")
	must(t, err)
	second, err := spaces.CreateSpace(ctx, definitionActorForTest(admin), "另一个权限组空间")
	must(t, err)
	_, err = spaces.SetSpaceMember(ctx, definitionActorForTest(admin), first.ID, member.MemberID, "member")
	must(t, err)

	directory, err := spaces.SpaceUserGroups(ctx, definitionActorForTest(admin), first.ID)
	must(t, err)
	if len(directory.SystemGroups) != 2 || directory.SystemGroups[0].ID != "admin" ||
		!slices.Equal(directory.SystemGroups[0].MemberIDs, []string{admin.MemberID}) ||
		directory.SystemGroups[1].ID != "member" ||
		!slices.Equal(directory.SystemGroups[1].MemberIDs, []string{member.MemberID, admin.MemberID}) ||
		directory.CustomGroups == nil || len(directory.CustomGroups) != 0 {
		t.Fatalf("incorrect initial space groups: %+v", directory)
	}
	for _, caller := range []testworld.Actor{tenantAdmin, foreign} {
		_, err := spaces.SpaceUserGroups(ctx, definitionActorForTest(caller), first.ID)
		requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	}
	_, err = spaces.SpaceUserGroups(ctx, definitionActorForTest(member), first.ID)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	app := installConfigurationTestApp(t, repo, tenantAdmin, "空间用户组权限应用")
	_, err = spaces.SpaceUserGroups(ctx, definitionActorForTest(app), first.ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	input := identityfixture.CreateTenantPermissionGroupInput{Name: "审核组", MemberIDs: []string{member.MemberID}}
	global, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(tenantAdmin), tenantAdmin.RequestID, input)
	must(t, err)
	local, err := spaces.CreateSpaceUserGroup(ctx, definitionActorForTest(admin), first.ID, input)
	must(t, err)
	if local.ID == global.ID || local.SpaceID != first.ID || local.Revision != 1 || !local.Active || !slices.Equal(local.MemberIDs, input.MemberIDs) {
		t.Fatalf("incorrect space group state: %+v", local)
	}
	_, err = spaces.CreateSpaceUserGroup(ctx, definitionActorForTest(admin), first.ID, input)
	requireDomainError(t, err, http.StatusConflict, "permission_group_name_conflict")
	_, err = spaces.CreateSpaceUserGroup(ctx, definitionActorForTest(admin), second.ID, input)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_permission_group_members")
	_, err = spaces.CreateSpaceUserGroup(ctx, definitionActorForTest(member), first.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	neighbour, err := spaces.CreateSpaceUserGroup(ctx, definitionActorForTest(admin), second.ID, identityfixture.CreateTenantPermissionGroupInput{Name: input.Name, MemberIDs: []string{}})
	must(t, err)
	_, err = spaces.SpaceUserGroup(ctx, definitionActorForTest(admin), first.ID, global.ID)
	requireDomainError(t, err, http.StatusNotFound, "permission_group_not_found")
	_, err = spaces.SpaceUserGroup(ctx, definitionActorForTest(admin), second.ID, local.ID)
	requireDomainError(t, err, http.StatusNotFound, "permission_group_not_found")
	_, err = repo.Identity.TenantPermissionGroup(ctx, testSubject(tenantAdmin), local.ID)
	requireDomainError(t, err, http.StatusNotFound, "permission_group_not_found")

	change := identityfixture.UpdateTenantPermissionGroupInput{Name: local.Name, Revision: local.Revision, Active: true, MemberIDs: local.MemberIDs}
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, testSubject(tenantAdmin), tenantAdmin.RequestID, local.ID, change)
	requireDomainError(t, err, http.StatusNotFound, "permission_group_not_found")
	_, err = spaces.UpdateSpaceUserGroup(ctx, definitionActorForTest(admin), second.ID, local.ID, change)
	requireDomainError(t, err, http.StatusNotFound, "permission_group_not_found")
	unchanged, err := spaces.UpdateSpaceUserGroup(ctx, definitionActorForTest(admin), first.ID, local.ID, change)
	must(t, err)
	if unchanged.Revision != local.Revision {
		t.Fatalf("no-op advanced revision: %+v", unchanged)
	}
	change.Active = false
	retired, err := spaces.UpdateSpaceUserGroup(ctx, definitionActorForTest(admin), first.ID, local.ID, change)
	must(t, err)
	if retired.Active || retired.Revision != local.Revision+1 {
		t.Fatalf("invalid inactive group revision: %+v", retired)
	}
	_, err = spaces.UpdateSpaceUserGroup(ctx, definitionActorForTest(admin), first.ID, local.ID, change)
	requireDomainError(t, err, http.StatusConflict, "stale_permission_group_revision")

	assertCatalog := func(groups []configmodel.TenantPermissionGroupSummary, want ...string) {
		t.Helper()
		ids := make([]string, len(groups))
		for i, group := range groups {
			ids[i] = group.ID
		}
		slices.Sort(ids)
		slices.Sort(want)
		if !slices.Equal(ids, want) {
			t.Fatalf("expected group IDs %v, got %+v", want, groups)
		}
	}
	catalog, err := repo.Identity.TenantPermissionGroups(ctx, testSubject(tenantAdmin))
	must(t, err)
	assertCatalog(catalog, global.ID)
	directory, err = spaces.SpaceUserGroups(ctx, definitionActorForTest(admin), first.ID)
	must(t, err)
	assertCatalog(directory.CustomGroups, local.ID)
	catalog, err = spaces.SpacePermissionGroups(ctx, definitionActorForTest(admin), first.ID)
	must(t, err)
	assertCatalog(catalog, global.ID, local.ID)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "权限组目录范围", SpaceID: second.ID})
	must(t, err)
	catalog, err = repo.Definition.ProjectPermissionGroups(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	assertCatalog(catalog, global.ID, neighbour.ID)

	_, err = spaces.SetSpaceMember(ctx, definitionActorForTest(admin), first.ID, member.MemberID, "admin")
	must(t, err)
	_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox ADD CONSTRAINT test_reject_membership_removal
		CHECK (event_type <> 'space.membership_updated' OR payload #>> '{data,action}' <> 'removed') NOT VALID`)
	must(t, err)
	if err := spaces.RemoveSpaceMember(ctx, definitionActorForTest(admin), first.ID, member.MemberID); err == nil {
		t.Fatal("removal committed despite injected outbox failure")
	}
	retained, err := spaces.SpaceUserGroup(ctx, definitionActorForTest(admin), first.ID, local.ID)
	must(t, err)
	if retained.Revision != retired.Revision || !slices.Equal(retained.MemberIDs, retired.MemberIDs) {
		t.Fatalf("outbox failure changed the local roster: %+v", retained)
	}
	directory, err = spaces.SpaceUserGroups(ctx, definitionActorForTest(admin), first.ID)
	must(t, err)
	if !slices.Equal(directory.SystemGroups[0].MemberIDs, []string{member.MemberID, admin.MemberID}) {
		t.Fatalf("outbox failure changed the system group: %+v", directory.SystemGroups)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox DROP CONSTRAINT test_reject_membership_removal`)
	must(t, err)
	must(t, spaces.RemoveSpaceMember(ctx, definitionActorForTest(admin), first.ID, member.MemberID))
	_, err = spaces.SetSpaceMember(ctx, definitionActorForTest(admin), first.ID, member.MemberID, "member")
	must(t, err)
	pruned, err := spaces.SpaceUserGroup(ctx, definitionActorForTest(admin), first.ID, local.ID)
	must(t, err)
	globalAfter, err := repo.Identity.TenantPermissionGroup(ctx, testSubject(tenantAdmin), global.ID)
	must(t, err)
	if pruned.Revision != retired.Revision+1 || pruned.MemberIDs == nil || len(pruned.MemberIDs) != 0 || globalAfter.Revision != global.Revision ||
		!slices.Equal(global.MemberIDs, globalAfter.MemberIDs) {
		t.Fatalf("removal and rejoin changed the wrong rosters: local=%+v global=%+v", pruned, globalAfter)
	}

	var groupEvents, membershipEvents int
	must(t, db.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE o.event_type LIKE 'space.user_group_%' AND o.payload #> '{data,memberIds}' IS NULL
			AND a.details #> '{after,memberIds}' IS NOT NULL),
		count(*) FILTER (WHERE o.event_type = 'space.membership_updated')
		FROM space_event_outbox o JOIN space_audit_events a ON (a.tenant_id, a.space_id, a.id) = (o.tenant_id, o.space_id, o.event_id)
		WHERE (o.tenant_id, o.space_id) = ($1, $2)`, admin.TenantID, first.ID).Scan(&groupEvents, &membershipEvents))
	if groupEvents != 3 || membershipEvents != 4 {
		t.Fatalf("unexpected group or membership event counts: %d, %d", groupEvents, membershipEvents)
	}
}

func TestSpaceUserGroupRemovalRetriesWithoutHoldingOtherGroupsOnPostgres(t *testing.T) {
	busy := make(chan struct{}, 1)
	db := pgfixture.OpenWithTracer(t, t.Context(), spaceGroupLockTracer{busy: busy})
	repo := projectfixture.New(db)
	spaces := repo.Definition
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	memberID := "chen"
	space, err := spaces.CreateSpace(t.Context(), definitionActorForTest(admin), "并发移除权限组成员")
	must(t, err)
	_, err = spaces.SetSpaceMember(t.Context(), definitionActorForTest(admin), space.ID, memberID, "member")
	must(t, err)
	createGroup := func(name string) identityfixture.TenantPermissionGroup {
		t.Helper()
		group, err := spaces.CreateSpaceUserGroup(t.Context(), definitionActorForTest(admin), space.ID,
			identityfixture.CreateTenantPermissionGroupInput{Name: name, MemberIDs: []string{memberID, admin.MemberID}})
		must(t, err)
		return group
	}
	groups := []identityfixture.TenantPermissionGroup{createGroup("第一个组"), createGroup("第二个组")}
	slices.SortFunc(groups, func(a, b identityfixture.TenantPermissionGroup) int { return strings.Compare(a.ID, b.ID) })
	err = spaces.RemoveSpaceMember(t.Context(), definitionActorForTest(admin), space.ID, admin.MemberID)
	requireDomainError(t, err, http.StatusConflict, "last_space_admin")

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	writer, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer writer.Rollback()
	takeGroupShare := func(id string) {
		t.Helper()
		var lockedID string
		must(t, writer.QueryRowContext(ctx, `SELECT id FROM tenant_permission_groups
			WHERE (tenant_id, id) = ($1, $2) FOR SHARE`, admin.TenantID, id).Scan(&lockedID))
	}
	// A project writer already holds the later group and still needs the first.
	takeGroupShare(groups[1].ID)
	done := make(chan error, 1)
	go func() { done <- spaces.RemoveSpaceMember(ctx, definitionActorForTest(admin), space.ID, memberID) }()
	select {
	case <-busy:
	case err := <-done:
		t.Fatalf("removal finished before retrying blocked group: %v", err)
	case <-ctx.Done():
		t.Fatal("removal waited on the writer instead of retrying the group locks")
	}
	takeGroupShare(groups[0].ID)
	for _, initial := range groups {
		current, err := spaces.SpaceUserGroup(ctx, definitionActorForTest(admin), space.ID, initial.ID)
		must(t, err)
		if current.Revision != initial.Revision || !slices.Equal(current.MemberIDs, initial.MemberIDs) {
			t.Fatalf("blocked removal published a partial group edit: %+v", current)
		}
	}
	var auditCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM space_event_outbox
		WHERE (tenant_id, space_id) = ($1, $2) AND (event_type = 'space.user_group_updated'
		OR (event_type = 'space.membership_updated' AND payload #>> '{data,action}' = 'removed'))`, admin.TenantID, space.ID).Scan(&auditCount))
	if auditCount != 0 {
		t.Fatalf("blocked or last-admin removal published %d events", auditCount)
	}
	must(t, writer.Commit())
	must(t, <-done)
	for _, initial := range groups {
		current, err := spaces.SpaceUserGroup(ctx, definitionActorForTest(admin), space.ID, initial.ID)
		must(t, err)
		if current.Revision != initial.Revision+1 || !slices.Equal(current.MemberIDs, []string{admin.MemberID}) {
			t.Fatalf("removal did not commit exactly once after writer finished: %+v", current)
		}
	}
}

type spaceGroupLockTracer struct{ busy chan<- struct{} }

type spaceGroupLockTraceKey struct{}

func (tracer spaceGroupLockTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "FOR UPDATE OF g NOWAIT") {
		return context.WithValue(ctx, spaceGroupLockTraceKey{}, true)
	}
	return ctx
}

func (tracer spaceGroupLockTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	var pgError *pgconn.PgError
	if ctx.Value(spaceGroupLockTraceKey{}) == true && errors.As(data.Err, &pgError) && pgError.Code == "55P03" {
		select {
		case tracer.busy <- struct{}{}:
		default:
		}
	}
}

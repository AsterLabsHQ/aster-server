package identity_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
)

func TestIdentityTenantDirectoryOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	svc := identity.NewService(platformdb.NewTxManager(db))

	input := identity.CreateTenantInput{Slug: "test-directory", Name: "Directory tenant", OwnerLogin: "directory-owner", OwnerName: "Owner"}
	tenant, err := svc.CreateTenant(ctx, input)
	mustIdentity(t, err)
	_, err = svc.CreateTenant(ctx, input)
	requireIdentityError(t, err, http.StatusConflict, "tenant_slug_taken")
	admin, err := authz.NewMemberSubject(tenant.TenantID, tenant.MemberID)
	mustIdentity(t, err)

	profile, err := svc.TenantProfile(ctx, admin)
	mustIdentity(t, err)
	if profile.ID != tenant.TenantID || profile.Name != input.Name || profile.Slug != input.Slug || profile.CreatedAt.IsZero() || profile.UpdatedAt.IsZero() {
		t.Fatalf("incorrect tenant profile: %+v", profile)
	}
	_, err = svc.SetTenantMemberActive(ctx, admin, "same-tenant", admin.MemberID(), false)
	requireIdentityError(t, err, http.StatusConflict, "last_tenant_owner")

	member, err := svc.CreateTenantMember(ctx, admin, "create-member", identitybiz.CreateTenantMemberInput{
		Kind: identity.MemberKindHuman, Name: "Member", Login: "directory-member",
	})
	mustIdentity(t, err)
	members, err := svc.TenantMembers(ctx, admin)
	mustIdentity(t, err)
	if len(members) != 2 || !slices.ContainsFunc(members, func(candidate identitybiz.TenantMember) bool { return candidate.ID == member.ID }) {
		t.Fatal("new member is missing from the tenant directory")
	}

	// The spare tenant owner has an active membership but a suspended account.
	execIdentity(t, ctx, db, `INSERT INTO tenant_admins (tenant_id,member_id,role) VALUES ($1,$2,'owner')`, tenant.TenantID, member.ID)
	execIdentity(t, ctx, db, `UPDATE users SET status='suspended',suspended_at=clock_timestamp()
		WHERE id=(SELECT user_id FROM tenant_members WHERE (tenant_id,id)=($1,$2))`, tenant.TenantID, member.ID)
	_, err = svc.SetTenantMemberActive(ctx, admin, "suspended-alternative", admin.MemberID(), false)
	requireIdentityError(t, err, http.StatusConflict, "last_tenant_owner")
	execIdentity(t, ctx, db, `DELETE FROM tenant_admins WHERE (tenant_id,member_id)=($1,$2)`, tenant.TenantID, member.ID)
	execIdentity(t, ctx, db, `UPDATE users SET status='active',suspended_at=NULL
		WHERE id=(SELECT user_id FROM tenant_members WHERE (tenant_id,id)=($1,$2))`, tenant.TenantID, member.ID)

	memberSubject, err := authz.NewMemberSubject(tenant.TenantID, member.ID)
	mustIdentity(t, err)
	details, err := svc.TenantMember(ctx, admin, member.ID)
	mustIdentity(t, err)
	if details.Profile == nil {
		t.Fatal("member details omit profile fields")
	}
	employmentNo := " employee-12 "
	update := identitybiz.UpdateTenantMemberProfileInput{Revision: details.Revision, Profile: &identitybiz.TenantMemberProfile{EmployeeNo: &employmentNo}}
	_, err = svc.UpdateTenantMemberProfile(ctx, memberSubject, "denied-update", member.ID, update)
	requireIdentityError(t, err, http.StatusForbidden, "tenant_admin_required")
	updated, err := svc.UpdateTenantMemberProfile(ctx, admin, "update-member", member.ID, update)
	mustIdentity(t, err)
	if updated.Revision <= details.Revision || updated.Profile == nil || updated.Profile.EmployeeNo == nil || *updated.Profile.EmployeeNo != "employee-12" {
		t.Fatal("profile normalization and revision did not persist")
	}
	_, err = svc.UpdateTenantMemberProfile(ctx, admin, "stale-update", member.ID, update)
	requireIdentityError(t, err, http.StatusConflict, "tenant_member_revision_conflict")

	var action, auditActor string
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT action, actor_member_id FROM tenant_member_audit_events
		WHERE (tenant_id, member_id, request_id) = ($1, $2, 'update-member')`,
		tenant.TenantID, member.ID).Scan(&action, &auditActor))
	if action != "profile_updated" || auditActor != admin.MemberID() {
		t.Fatalf("incorrect member audit provenance: %q by %q", action, auditActor)
	}
	mustIdentity(t, identityfixture.BootstrapTenantAdmin(ctx, db, tenant.TenantID, member.ID))
	updated, err = svc.TenantMember(ctx, memberSubject, member.ID)
	mustIdentity(t, err)
	if !updated.TenantAdmin {
		t.Fatal("fixture grant did not authorize the new administrator")
	}

	recovery, err := svc.OperatorPasswordSetup(ctx, tenant.TenantID, admin.MemberID())
	mustIdentity(t, err)
	_, err = svc.MemberPasswordSetup(ctx, tenant.TenantID, tenant.Setup.Token)
	requireIdentityError(t, err, http.StatusNotFound, "invalid_password_setup")
	_, err = svc.MemberPasswordSetup(ctx, tenant.TenantID, recovery.Token)
	mustIdentity(t, err)
}

func TestIdentityTenantMemberDeactivationOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	txManager := platformdb.NewTxManager(db)
	plain := identity.NewService(txManager)

	const tenantID, spaceID = "deactivation", "deactivation-space"
	seedIdentityTenant(t, ctx, db, tenantID)
	admin := seedIdentityMember(t, ctx, db, tenantID, "administrator", true)
	target, err := plain.CreateTenantMember(ctx, admin, "provision-deactivation", identitybiz.CreateTenantMemberInput{
		Kind: identity.MemberKindHuman, Name: "Deactivate me", Login: "deactivation",
	})
	mustIdentity(t, err)
	memberID := target.ID
	setup, err := plain.IssuePasswordSetup(ctx, admin, memberID)
	mustIdentity(t, err)
	session, err := plain.CompleteMemberPasswordSetup(ctx, tenantID, setup.Token, "temporary test password")
	mustIdentity(t, err)

	execIdentity(t, ctx, db, `INSERT INTO spaces (tenant_id, id, name) VALUES ($1, $2, $2)`, tenantID, spaceID)
	execIdentity(t, ctx, db, `INSERT INTO projects (tenant_id, id, name, space_id)
		VALUES ($1, 'z-project', 'z-project', $2), ($1, 'a-project', 'a-project', $2)`, tenantID, spaceID)
	execIdentity(t, ctx, db, `INSERT INTO project_members (tenant_id, project_id, member_id, role)
		VALUES ($1, 'z-project', $2, 'admin'), ($1, 'a-project', $2, 'editor')`, tenantID, memberID)
	execIdentity(t, ctx, db, `INSERT INTO space_members (tenant_id, space_id, member_id, role) VALUES ($1, $2, $3, 'admin')`,
		tenantID, spaceID, memberID)

	_, err = plain.SetTenantMemberActive(ctx, admin, "last-project-admin", memberID, false)
	requireIdentityError(t, err, http.StatusConflict, "last_project_admin")
	execIdentity(t, ctx, db, `INSERT INTO project_members (tenant_id, project_id, member_id, role)
		VALUES ($1, 'z-project', $2, 'admin')`, tenantID, admin.MemberID())
	_, err = plain.SetTenantMemberActive(ctx, admin, "last-space-admin", memberID, false)
	requireIdentityError(t, err, http.StatusConflict, "last_space_admin")
	execIdentity(t, ctx, db, `INSERT INTO space_members (tenant_id, space_id, member_id, role) VALUES ($1, $2, $3, 'admin')`,
		tenantID, spaceID, admin.MemberID())

	_, err = plain.SetTenantMemberActive(ctx, admin, "unwired", memberID, false)
	if err == nil {
		t.Fatal("deactivation succeeded despite missing project cleanup")
	}
	_, err = plain.ResolveMemberSession(ctx, tenantID, session.Token)
	mustIdentity(t, err)

	cleanupFailure := errors.New("simulated project cleanup failure")
	failCleanup := true
	var cleaned []string
	configured := identity.NewService(txManager, identity.WithProjectMemberDeactivation(
		func(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID, projectID, targetMemberID string) error {
			if subject != admin || requestID != "deactivate-member" || targetMemberID != memberID {
				t.Fatal("cleanup is missing the original caller or operation")
			}
			var suspended bool
			if err := tx.QueryRowContext(ctx, `SELECT disabled_at IS NOT NULL FROM tenant_members
				WHERE (tenant_id, id) = ($1, $2)`, tenantID, memberID).Scan(&suspended); err != nil {
				return err
			}
			if !suspended {
				t.Fatal("project cleanup ran before member deactivation")
			}
			cleaned = append(cleaned, projectID)
			if _, err := tx.ExecContext(ctx, `UPDATE projects SET name = 'cleaned' WHERE (tenant_id, id) = ($1, $2)`,
				tenantID, projectID); err != nil {
				return err
			}
			if failCleanup && projectID == "z-project" {
				return cleanupFailure
			}
			return nil
		}))
	_, err = configured.SetTenantMemberActive(ctx, admin, "deactivate-member", memberID, false)
	if !errors.Is(err, cleanupFailure) {
		t.Fatalf("expected project cleanup failure, got %v", err)
	}
	if !slices.Equal(cleaned, []string{"a-project", "z-project"}) {
		t.Fatalf("cleanup order: %v", cleaned)
	}
	var changedProjects int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT count(*) FROM projects WHERE tenant_id = $1 AND name = 'cleaned'`,
		tenantID).Scan(&changedProjects))
	if changedProjects != 0 {
		t.Fatal("project changes escaped the rolled-back identity transaction")
	}
	_, err = plain.ResolveMemberSession(ctx, tenantID, session.Token)
	mustIdentity(t, err)

	failCleanup, cleaned = false, nil
	member, err := configured.SetTenantMemberActive(ctx, admin, "deactivate-member", memberID, false)
	mustIdentity(t, err)
	if member.Active || member.DisabledAt == nil || !slices.Equal(cleaned, []string{"a-project", "z-project"}) {
		t.Fatal("successful deactivation did not commit in project order")
	}
	_, err = plain.ResolveMemberSession(ctx, tenantID, session.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	member, err = configured.SetTenantMemberActive(ctx, admin, "resume-member", memberID, true)
	mustIdentity(t, err)
	if !member.Active || member.DisabledAt != nil {
		t.Fatal("resuming a member did not restore membership")
	}
	_, err = plain.ResolveMemberSession(ctx, tenantID, session.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
}

package identity_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	identitydata "github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestManagedAccountCannotBeAttachedAcrossTenantsOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	identities := identitydata.NewService(platformdb.NewTxManager(db))
	created, err := identities.CreateTenant(ctx, identitydata.CreateTenantInput{
		Slug: "managed-scope", Name: "Managed scope", OwnerName: "Scope owner", OwnerLogin: "scope-owner",
	})
	mustIdentity(t, err)
	var userID uuid.UUID
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT user_id FROM tenant_members WHERE (tenant_id,id)=($1,$2)`,
		created.TenantID, created.MemberID).Scan(&userID))
	otherTenant := otherTenantAdmin(t, db).TenantID
	thirdTenant := otherTenantAdmin(t, db).TenantID
	// These fixtures use direct SQL to verify the invariant independently of the domain.
	results := make(chan error, 2)
	start := make(chan struct{})
	for _, tenantID := range []string{otherTenant, thirdTenant} {
		memberID, err := uuid.NewV7()
		mustIdentity(t, err)
		go func() {
			<-start
			_, err := db.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id,id,user_id) VALUES ($1,$2,$3)`,
				tenantID, memberID.String(), userID)
			results <- err
		}()
	}
	close(start)
	for range 2 {
		var sqlError *pgconn.PgError
		if err := <-results; !errors.As(err, &sqlError) || sqlError.Code != "23514" {
			t.Fatalf("managed-account attachment should fail in the database: %v", err)
		}
	}
	var count int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT count(*) FROM tenant_members WHERE user_id=$1`, userID).Scan(&count))
	if count != 1 {
		t.Fatalf("managed account has %d memberships", count)
	}
	_, err = db.ExecContext(ctx, `UPDATE users SET managed_by_tenant_id=NULL WHERE id=$1`, userID)
	var sqlError *pgconn.PgError
	if !errors.As(err, &sqlError) || sqlError.Code != "23514" {
		t.Fatalf("managed-account ownership changed: %v", err)
	}
}

func TestTenantOwnersCannotConcurrentlyDemoteEachOtherOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	identities := identitydata.NewService(platformdb.NewTxManager(db))
	first, err := identities.CreateTenant(ctx, identitydata.CreateTenantInput{
		Slug: "owner-race", Name: "Owner race", OwnerName: "First owner", OwnerLogin: "owner-first",
	})
	mustIdentity(t, err)
	owner, err := authz.NewMemberSubject(first.TenantID, first.MemberID)
	mustIdentity(t, err)
	const password = "owner role change test password"
	firstSession, err := identities.CompleteMemberPasswordSetup(ctx, first.TenantID, first.Setup.Token, password)
	mustIdentity(t, err)
	_, err = identities.SetTenantMemberRole(ctx, owner, "last-demotion", owner.MemberID(), "member", firstSession.Token)
	requireIdentityError(t, err, http.StatusConflict, "last_tenant_owner")
	_, err = identities.SetTenantMemberActive(ctx, owner, "last-disable", owner.MemberID(), false)
	requireIdentityError(t, err, http.StatusConflict, "last_tenant_owner")

	second, err := identities.CreateTenantMember(ctx, owner, "create-second", identitybiz.CreateTenantMemberInput{
		Kind: identitydata.MemberKindHuman, Name: "Second owner", Login: "owner-second",
	})
	mustIdentity(t, err)
	secondActor, err := authz.NewMemberSubject(first.TenantID, second.ID)
	mustIdentity(t, err)
	setup, err := identities.IssuePasswordSetup(ctx, owner, second.ID)
	mustIdentity(t, err)
	secondSession, err := identities.CompleteMemberPasswordSetup(ctx, first.TenantID, setup.Token, password)
	mustIdentity(t, err)
	_, err = identities.SetTenantMemberRole(ctx, owner, "grant-admin", second.ID, "admin", firstSession.Token)
	mustIdentity(t, err)
	_, err = identities.SetTenantMemberActive(ctx, secondActor, "admin-disable-owner", owner.MemberID(), false)
	requireIdentityError(t, err, http.StatusForbidden, "tenant_owner_required")
	_, err = identities.SetTenantMemberRole(ctx, secondActor, "admin-role-change", second.ID, "owner", secondSession.Token)
	requireIdentityError(t, err, http.StatusForbidden, "tenant_owner_required")

	digest := sha256.Sum256([]byte(firstSession.Token))
	execIdentity(t, ctx, db, `UPDATE member_sessions SET authenticated_at=created_at-interval '20 minutes' WHERE digest=$1`, digest[:])
	_, err = identities.SetTenantMemberRole(ctx, owner, "stale-recent", second.ID, "owner", firstSession.Token)
	requireIdentityError(t, err, http.StatusForbidden, "recent_authentication_required")
	execIdentity(t, ctx, db, `UPDATE member_sessions SET authenticated_at=created_at WHERE digest=$1`, digest[:])
	_, err = identities.SetTenantMemberRole(ctx, owner, "grant-owner", second.ID, "owner", firstSession.Token)
	mustIdentity(t, err)

	results := make(chan error, 2)
	start := make(chan struct{})
	for _, command := range []struct {
		actor  authz.Subject
		target string
		token  string
	}{
		{owner, second.ID, firstSession.Token},
		{secondActor, owner.MemberID(), secondSession.Token},
	} {
		go func() {
			<-start
			_, err := identities.SetTenantMemberRole(ctx, command.actor, "race-demotion", command.target, "member", command.token)
			results <- err
		}()
	}
	close(start)
	var succeeded int
	for range 2 {
		if err := <-results; err == nil {
			succeeded++
		} else {
			public, ok := errs.As(err)
			if !ok || public.Code != "tenant_owner_required" {
				t.Fatalf("loser should no longer be authorized: %v", err)
			}
		}
	}
	var owners, audits int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM tenant_admins WHERE tenant_id=$1 AND role='owner'),
		(SELECT count(*) FROM tenant_member_audit_events WHERE tenant_id=$1 AND request_id='race-demotion'
			AND action='role_changed' AND changed_fields=ARRAY['tenantRole'])`, first.TenantID).Scan(&owners, &audits))
	if succeeded != 1 || owners != 1 || audits != 1 {
		t.Fatalf("role race left %d successes, %d owners, and %d audit events", succeeded, owners, audits)
	}
}

func TestSingleTenantConcurrentProvisioningOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	identities := identitydata.NewService(platformdb.NewTxManager(db))
	results := make(chan error, 2)
	start := make(chan struct{})
	for _, slug := range []string{"single-first", "single-second"} {
		go func() {
			<-start
			_, err := identities.CreateTenant(ctx, identitydata.CreateTenantInput{
				Slug: slug, Name: "Single tenant", OwnerLogin: "single-owner", OwnerName: "Single owner", SingleTenant: true,
			})
			results <- err
		}()
	}
	close(start)
	var successes int
	for range 2 {
		if err := <-results; err == nil {
			successes++
		} else {
			requireIdentityError(t, err, http.StatusConflict, "single_tenant_limit")
		}
	}
	if successes != 1 {
		t.Fatalf("single mode provisioned %d tenants", successes)
	}
}

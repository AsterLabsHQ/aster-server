package identity_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	domainidentity "ones.local/backend/internal/domain/identity"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/pgfixture"
)

func TestGlobalUserProfileLifecycleOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	identities := domainidentity.NewService(platformdb.NewTxManager(db))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	const issuer, subject = "https://identity.example.test/users", "profile-lifecycle"
	member, err := identities.CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, domainidentity.CreateTenantMemberInput{Kind: domainidentity.MemberKindHuman, Name: "Profile lifecycle", Issuer: issuer, Subject: subject})
	mustIdentity(t, err)
	var userID string
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT user_id FROM tenant_members WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, member.ID).Scan(&userID))

	readTimestamps := func() (time.Time, time.Time, sql.NullTime) {
		t.Helper()
		var createdAt, updatedAt time.Time
		var lastLogin sql.NullTime
		mustIdentity(t, db.QueryRowContext(ctx, `SELECT created_at,updated_at,last_login_at FROM users WHERE id=$1`, userID).
			Scan(&createdAt, &updatedAt, &lastLogin))
		return createdAt, updatedAt, lastLogin
	}
	createdAt, initialUpdate, lastLogin := readTimestamps()
	if createdAt.IsZero() || !createdAt.Equal(initialUpdate) || lastLogin.Valid {
		t.Fatalf("new account times did not match their database defaults: %v %v %+v", createdAt, initialUpdate, lastLogin)
	}
	var audited bool
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM users account JOIN user_account_audit_events audit ON audit.user_id = account.id
		JOIN tenant_members creator ON (creator.tenant_id, creator.id) = (account.created_by_tenant_id, account.created_by_member_id)
		WHERE account.id = $1 AND account.creation_source = 'tenant_admin'
		AND (creator.tenant_id, creator.id) = ($2, $3) AND account.created_by_user_id = creator.user_id
		AND (audit.actor_user_id, audit.actor_tenant_id, audit.actor_member_id) = (creator.user_id, creator.tenant_id, creator.id)
		AND audit.action = 'created' AND audit.previous_status IS NULL AND audit.new_status = 'active'
		AND audit.revision = 1 AND audit.occurred_at = account.created_at
		AND audit.actor_database_login = SESSION_USER AND audit.actor_database_role = CURRENT_USER)`,
		userID, admin.TenantID, admin.MemberID).Scan(&audited))
	if !audited {
		t.Fatal("new account did not preserve its tenant creator and creation event")
	}
	_, err = db.ExecContext(ctx, `UPDATE users SET creation_source = 'operator', created_by_user_id = NULL,
		created_by_tenant_id = NULL, created_by_member_id = NULL WHERE id = $1`, userID)
	var invalidProvenance *pgconn.PgError
	if !errors.As(err, &invalidProvenance) || invalidProvenance.Code != "23514" {
		t.Fatalf("updating account creation provenance did not fail: %v", err)
	}
	var hasInitialProfile bool
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT avatar_url IS NOT NULL OR locale IS NOT NULL OR time_zone IS NOT NULL FROM users WHERE id=$1`, userID).
		Scan(&hasInitialProfile))
	if hasInitialProfile {
		t.Fatal("new account contained profile values that were not provided")
	}
	_, err = db.ExecContext(ctx, `UPDATE users SET name=name WHERE id=$1`, userID)
	mustIdentity(t, err)
	_, noOpUpdate, _ := readTimestamps()
	if !noOpUpdate.Equal(initialUpdate) {
		t.Fatal("a no-op profile write changed updated_at")
	}
	_, err = db.ExecContext(ctx, `UPDATE users SET locale='zh-SG',time_zone='Asia/Singapore' WHERE id=$1`, userID)
	mustIdentity(t, err)
	_, profileUpdate, _ := readTimestamps()
	if !profileUpdate.After(initialUpdate) {
		t.Fatal("a real profile write did not advance updated_at")
	}

	_, err = identities.CreateMemberSession(ctx, admin.TenantID, issuer, "wrong-subject", domainidentity.MemberSessionProvider{})
	requireIdentityError(t, err, http.StatusForbidden, "member_identity_not_bound")
	_, err = db.ExecContext(ctx, `CREATE FUNCTION fail_account_login_update() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'test login persistence failure'; END;
		$$;
		CREATE TRIGGER reject_account_login_update BEFORE UPDATE OF last_login_at ON users FOR EACH ROW
		EXECUTE FUNCTION fail_account_login_update()`)
	mustIdentity(t, err)
	if _, err := identities.CreateMemberSession(ctx, admin.TenantID, issuer, subject, domainidentity.MemberSessionProvider{}); err == nil {
		t.Fatal("session establishment succeeded with a rejected account update")
	}
	var count int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT count(*) FROM member_sessions WHERE (tenant_id,member_id)=($1,$2)`, admin.TenantID, member.ID).
		Scan(&count))
	_, afterFailure, lastLogin := readTimestamps()
	if count != 0 || lastLogin.Valid || !afterFailure.Equal(profileUpdate) {
		t.Fatalf("failed login changed session or account state: sessions=%d lastLogin=%+v updatedAt=%v", count, lastLogin, afterFailure)
	}
	_, err = db.ExecContext(ctx, `DROP TRIGGER reject_account_login_update ON users`)
	mustIdentity(t, err)

	credential, err := identities.CreateMemberSession(ctx, admin.TenantID, issuer, subject, domainidentity.MemberSessionProvider{})
	mustIdentity(t, err)
	_, err = identities.ResolveMemberSession(ctx, credential.Token)
	mustIdentity(t, err)
	digest := sha256.Sum256([]byte(credential.Token))
	var loginTime time.Time
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT created_at FROM member_sessions WHERE digest=$1`, digest[:]).Scan(&loginTime))
	actualCreated, actualUpdated, lastLogin := readTimestamps()
	if !lastLogin.Valid || !lastLogin.Time.Equal(loginTime) || !actualUpdated.Equal(profileUpdate) || !actualCreated.Equal(createdAt) {
		t.Fatalf("successful login did not preserve the exact lifecycle timings: %v %v %+v", actualCreated, actualUpdated, lastLogin)
	}
	var bindingCreatedAt, bindingUpdatedAt, bindingLastUsedAt, memberLastLogin time.Time
	var revision int64
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT i.created_at, i.updated_at, i.last_used_at, m.last_login_at, u.revision
		FROM member_oidc_identities i JOIN users u ON u.id = i.user_id
		JOIN tenant_members m ON m.user_id = u.id
		WHERE (i.issuer, i.subject, m.tenant_id, m.id) = ($1, $2, $3, $4)`, issuer, subject, admin.TenantID, member.ID).
		Scan(&bindingCreatedAt, &bindingUpdatedAt, &bindingLastUsedAt, &memberLastLogin, &revision))
	if !bindingCreatedAt.Equal(bindingUpdatedAt) || !bindingLastUsedAt.Equal(loginTime) || !memberLastLogin.Equal(loginTime) || revision != 2 {
		t.Fatalf("successful login did not atomically update last use without a profile revision: %v %v %v %v %d",
			bindingCreatedAt, bindingUpdatedAt, bindingLastUsedAt, memberLastLogin, revision)
	}
	_, err = identities.SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, member.ID, false)
	mustIdentity(t, err)
	_, err = identities.CreateMemberSession(ctx, admin.TenantID, issuer, subject, domainidentity.MemberSessionProvider{})
	requireIdentityError(t, err, http.StatusForbidden, "member_identity_not_bound")
	_, disabledUpdate, lastLogin := readTimestamps()
	if !lastLogin.Valid || !lastLogin.Time.Equal(loginTime) || !disabledUpdate.Equal(profileUpdate) {
		t.Fatal("disabling a tenant membership changed global account lifecycle timings")
	}
}

func TestAccountAndBindingSessionRevocationOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	identities := domainidentity.NewService(platformdb.NewTxManager(db))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	other := otherTenantAdmin(t, db)
	const issuer, primary, extra = "https://identity.example.test/account-lifecycle", "primary-subject", "extra-subject"
	input := domainidentity.CreateTenantMemberInput{Kind: domainidentity.MemberKindHuman, Name: "Account lifecycle", Issuer: issuer, Subject: primary}
	member, err := identities.CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, input)
	mustIdentity(t, err)
	_, err = identities.CreateTenantMember(ctx, identitySubjectForTest(other), other.RequestID, input)
	mustIdentity(t, err)
	mustIdentity(t, identities.BindMemberOIDC(ctx, admin.TenantID, member.ID, issuer, extra))

	login := func(tenant, subject string) domainidentity.MemberSessionCredential {
		t.Helper()
		credential, err := identities.CreateMemberSession(ctx, tenant, issuer, subject, domainidentity.MemberSessionProvider{})
		mustIdentity(t, err)
		return credential
	}
	assertRejected := func(credential domainidentity.MemberSessionCredential) {
		t.Helper()
		_, err := identities.ResolveMemberSession(ctx, credential.Token)
		requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	}
	first, second, unrelated := login(admin.TenantID, primary), login(other.TenantID, primary), login(admin.TenantID, extra)
	_, err = db.ExecContext(ctx, `UPDATE member_oidc_identities SET revoked_at = clock_timestamp()
		WHERE (issuer, subject) = ($1, $2)`, issuer, primary)
	mustIdentity(t, err)
	assertRejected(first)
	assertRejected(second)
	_, err = identities.ResolveMemberSession(ctx, unrelated.Token)
	mustIdentity(t, err)
	_, err = identities.CreateMemberSession(ctx, admin.TenantID, issuer, primary, domainidentity.MemberSessionProvider{})
	requireIdentityError(t, err, http.StatusForbidden, "member_identity_not_bound")
	err = identities.BindMemberOIDC(ctx, admin.TenantID, member.ID, issuer, primary)
	requireIdentityError(t, err, http.StatusConflict, "member_identity_revoked")
	_, err = db.ExecContext(ctx, `UPDATE member_oidc_identities SET revoked_at = NULL WHERE (issuer, subject) = ($1, $2)`, issuer, primary)
	mustIdentity(t, err)
	assertRejected(first)
	assertRejected(second)
	first, second = login(admin.TenantID, primary), login(other.TenantID, primary)

	_, err = db.ExecContext(ctx, `UPDATE users SET status = 'suspended', suspended_at = clock_timestamp()
		WHERE id = (SELECT user_id FROM member_oidc_identities WHERE (issuer, subject) = ($1, $2))`, issuer, primary)
	mustIdentity(t, err)
	assertRejected(first)
	assertRejected(second)
	assertRejected(unrelated)
	_, err = identities.CreateMemberSession(ctx, other.TenantID, issuer, primary, domainidentity.MemberSessionProvider{})
	requireIdentityError(t, err, http.StatusForbidden, "member_identity_not_bound")
	_, err = db.ExecContext(ctx, `UPDATE users SET status = 'active', suspended_at = NULL
		WHERE id = (SELECT user_id FROM member_oidc_identities WHERE (issuer, subject) = ($1, $2))`, issuer, primary)
	mustIdentity(t, err)
	assertRejected(first)
	assertRejected(second)
	assertRejected(unrelated)
	activeAgain := login(other.TenantID, primary)
	_, err = db.ExecContext(ctx, `UPDATE users SET status = 'closed', closed_at = clock_timestamp()
		WHERE id = (SELECT user_id FROM member_oidc_identities WHERE (issuer, subject) = ($1, $2))`, issuer, primary)
	mustIdentity(t, err)
	assertRejected(activeAgain)
	_, err = db.ExecContext(ctx, `UPDATE users SET status = 'active', closed_at = NULL
		WHERE id = (SELECT user_id FROM member_oidc_identities WHERE (issuer, subject) = ($1, $2))`, issuer, primary)
	var closedAccount *pgconn.PgError
	if !errors.As(err, &closedAccount) || closedAccount.Code != "23514" {
		t.Fatalf("closing an account was reversible: %v", err)
	}
	var actions string
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT string_agg(action, ',' ORDER BY revision) FROM user_account_audit_events
		WHERE user_id = (SELECT user_id FROM member_oidc_identities WHERE (issuer, subject) = ($1, $2))`, issuer, primary).Scan(&actions))
	if actions != "created,suspended,reactivated,closed" {
		t.Fatalf("incomplete account lifecycle audit: %s", actions)
	}
}

func TestUserContactConstraintsOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	var userID, otherID uuid.UUID
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT user_id FROM tenant_members WHERE (tenant_id, id) = ($1, $2)`,
		schema.DemoTenantID, schema.DemoMemberID).Scan(&userID))
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT id FROM users WHERE id <> $1 ORDER BY id LIMIT 1`, userID).Scan(&otherID))
	insert := func(id, owner uuid.UUID, kind, value string, primary bool) error {
		_, err := db.ExecContext(ctx, `INSERT INTO user_contacts (id, user_id, kind, value, normalized_value, is_primary, verified_at)
			VALUES ($1, $2, $3, $4, $4, $5, statement_timestamp())`, id, owner, kind, value, primary)
		return err
	}
	nextID := func() uuid.UUID {
		t.Helper()
		id, err := uuid.NewV7()
		mustIdentity(t, err)
		return id
	}
	assertSQLState := func(err error, state string) {
		t.Helper()
		var pgError *pgconn.PgError
		if !errors.As(err, &pgError) || pgError.Code != state {
			t.Fatalf("want SQLSTATE %s, got %v", state, err)
		}
	}
	first := nextID()
	mustIdentity(t, insert(first, userID, "email", "hello@example.test", true))
	assertSQLState(insert(nextID(), userID, "email", "another@example.test", true), "23505")
	assertSQLState(insert(nextID(), userID, "email", "hello@example.test", false), "23505")
	assertSQLState(insert(uuid.New(), userID, "email", "legacy@example.test", false), "23514")
	mustIdentity(t, insert(nextID(), otherID, "email", "hello@example.test", true))
	mustIdentity(t, insert(nextID(), userID, "phone", "+6591234567", true))
	var invalidated bool
	mustIdentity(t, db.QueryRowContext(ctx, `UPDATE user_contacts SET value = 'changed@example.test', normalized_value = 'changed@example.test'
		WHERE id = $1 RETURNING verified_at IS NULL`, first).Scan(&invalidated))
	if !invalidated {
		t.Fatal("editing a verified address did not clear verification")
	}
}

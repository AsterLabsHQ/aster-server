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

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	identitydata "github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestGlobalUserProfileLifecycleOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	identities := identitydata.NewService(platformdb.NewTxManager(db))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	const loginName, password = "profile-lifecycle", "profile lifecycle setup password"
	member, err := identities.CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identitybiz.CreateTenantMemberInput{Kind: identitydata.MemberKindHuman, Name: "Profile lifecycle", Login: loginName})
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

	_, err = identities.PasswordLogin(ctx, admin.TenantID, identitybiz.PasswordLoginInput{Login: "wrong-login", Password: password})
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	setup, err := identities.IssuePasswordSetup(ctx, identitySubjectForTest(admin), member.ID)
	mustIdentity(t, err)
	_, err = db.ExecContext(ctx, `CREATE FUNCTION fail_account_login_update() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'test login persistence failure'; END;
		$$;
		CREATE TRIGGER reject_account_login_update BEFORE UPDATE OF last_login_at ON users FOR EACH ROW
		EXECUTE FUNCTION fail_account_login_update()`)
	mustIdentity(t, err)
	if _, err := identities.CompleteMemberPasswordSetup(ctx, admin.TenantID, setup.Token, password); err == nil {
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

	credential, err := identities.CompleteMemberPasswordSetup(ctx, admin.TenantID, setup.Token, password)
	mustIdentity(t, err)
	_, err = identities.ResolveMemberSession(ctx, admin.TenantID, credential.Token)
	mustIdentity(t, err)
	digest := sha256.Sum256([]byte(credential.Token))
	var loginTime time.Time
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT created_at FROM member_sessions WHERE digest=$1`, digest[:]).Scan(&loginTime))
	actualCreated, actualUpdated, lastLogin := readTimestamps()
	if !lastLogin.Valid || !lastLogin.Time.Equal(loginTime) || !actualUpdated.Equal(profileUpdate) || !actualCreated.Equal(createdAt) {
		t.Fatalf("successful login did not preserve the exact lifecycle timings: %v %v %+v", actualCreated, actualUpdated, lastLogin)
	}
	var memberLastLogin time.Time
	var revision int64
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT m.last_login_at,u.revision FROM tenant_members m
		JOIN users u ON u.id=m.user_id WHERE (m.tenant_id,m.id)=($1,$2)`, admin.TenantID, member.ID).
		Scan(&memberLastLogin, &revision))
	if !memberLastLogin.Equal(loginTime) || revision != 2 {
		t.Fatalf("login did not atomically update member login time without a profile revision: %v revision=%d", memberLastLogin, revision)
	}
	_, err = identities.SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, member.ID, false)
	mustIdentity(t, err)
	_, err = identities.PasswordLogin(ctx, admin.TenantID, identitybiz.PasswordLoginInput{Login: loginName, Password: password})
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	_, disabledUpdate, lastLogin := readTimestamps()
	if !lastLogin.Valid || !lastLogin.Time.Equal(loginTime) || !disabledUpdate.Equal(profileUpdate) {
		t.Fatal("disabling a tenant membership changed global account lifecycle timings")
	}
}

func TestPersonalAccountSessionRevocationOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	identities := identitydata.NewService(platformdb.NewTxManager(db))
	tenantID := schema.DemoTenantID
	otherTenantID := otherTenantAdmin(t, db).TenantID
	const contact, password = "account-lifecycle@example.test", "personal lifecycle test password"
	userID := seedPersonalTestAccount(t, ctx, db, "Account lifecycle", "")
	mustIdentity(t, identities.SetAccountContact(ctx, userID, "email", contact))
	attachPersonalTestMember(t, ctx, db, tenantID, userID)
	attachPersonalTestMember(t, ctx, db, otherTenantID, userID)
	setup, err := identities.OperatorPersonalPasswordSetup(ctx, "email", contact)
	mustIdentity(t, err)
	account, err := identities.CompleteAccountPasswordSetup(ctx, setup.Token, password)
	mustIdentity(t, err)

	input := identitybiz.PasswordLoginInput{Login: contact, Password: password}
	signIn := func(tenant string) identitybiz.MemberSessionCredential {
		t.Helper()
		credential, err := identities.PasswordLogin(ctx, tenant, input)
		mustIdentity(t, err)
		return credential
	}
	assertRejected := func(credential identitybiz.MemberSessionCredential) {
		t.Helper()
		_, err := identities.ResolveMemberSession(ctx, credential.TenantID, credential.Token)
		requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	}
	first, second := signIn(tenantID), signIn(otherTenantID)
	execIdentity(t, ctx, db, `UPDATE users SET status='suspended',suspended_at=clock_timestamp() WHERE id=$1`, userID)
	assertRejected(first)
	assertRejected(second)
	_, err = identities.ResolveAccountSession(ctx, account.Token)
	requireIdentityStatus(t, err, http.StatusUnauthorized)
	_, err = identities.PasswordLogin(ctx, otherTenantID, input)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_login_credentials")

	execIdentity(t, ctx, db, `UPDATE users SET status='active',suspended_at=NULL WHERE id=$1`, userID)
	assertRejected(first)
	assertRejected(second)
	_, err = identities.ResolveAccountSession(ctx, account.Token)
	requireIdentityStatus(t, err, http.StatusUnauthorized)
	activeAgain := signIn(otherTenantID)
	execIdentity(t, ctx, db, `UPDATE users SET status='closed',closed_at=clock_timestamp() WHERE id=$1`, userID)
	assertRejected(activeAgain)
	_, err = db.ExecContext(ctx, `UPDATE users SET status='active',closed_at=NULL WHERE id=$1`, userID)
	var closedAccount *pgconn.PgError
	if !errors.As(err, &closedAccount) || closedAccount.Code != "23514" {
		t.Fatalf("closing an account was reversible: %v", err)
	}
	var actions string
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT string_agg(action, ',' ORDER BY revision)
		FROM user_account_audit_events WHERE user_id=$1`, userID).Scan(&actions))
	if actions != "created,suspended,reactivated,closed" {
		t.Fatalf("incomplete account lifecycle audit: %s", actions)
	}
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT string_agg(action, ',' ORDER BY id)
		FROM account_credential_audit_events WHERE user_id=$1`, userID).Scan(&actions))
	if actions != "password_setup_issued,password_reset" {
		t.Fatalf("incomplete credential lifecycle audit: %s", actions)
	}
}

func TestVerifiedAccountContactConstraintsOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	identities := identitydata.NewService(platformdb.NewTxManager(db))
	userID := seedPersonalTestAccount(t, ctx, db, "Personal One", "")
	otherID := seedPersonalTestAccount(t, ctx, db, "Personal Two", "")
	var managedID uuid.UUID
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT user_id FROM tenant_members WHERE (tenant_id,id)=($1,$2)`,
		schema.DemoTenantID, schema.DemoMemberID).Scan(&managedID))
	mustIdentity(t, identities.SetAccountContact(ctx, userID, "email", " Hello@Example.Test "))
	mustIdentity(t, identities.SetAccountContact(ctx, userID, "phone", "+6591234567"))
	mustIdentity(t, identities.SetAccountContact(ctx, userID, "email", "hello@example.test"))
	requireIdentityError(t, identities.SetAccountContact(ctx, otherID, "email", "hello@example.test"), http.StatusConflict, "account_contact_taken")
	requireIdentityError(t, identities.SetAccountContact(ctx, managedID, "email", "managed@example.test"), http.StatusNotFound, "personal_account_not_found")

	assertSQLState := func(err error, state string) {
		t.Helper()
		var pgError *pgconn.PgError
		if !errors.As(err, &pgError) || pgError.Code != state {
			t.Fatalf("want SQLSTATE %s, got %v", state, err)
		}
	}
	_, err := db.ExecContext(ctx, `INSERT INTO account_contacts (user_id,kind,normalized_value,verified_at)
		VALUES ($1,'email','unverified@example.test',NULL)`, userID)
	assertSQLState(err, "23502")
	_, err = db.ExecContext(ctx, `INSERT INTO account_contacts (user_id,kind,normalized_value,verified_at)
		VALUES ($1,'email','managed@example.test',statement_timestamp())`, managedID)
	assertSQLState(err, "23514")
}

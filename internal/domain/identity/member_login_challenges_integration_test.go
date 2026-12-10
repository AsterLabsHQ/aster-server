package identity_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/domain/identity"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/testworld"
)

func TestMemberLoginChallengesAndSessionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openIdentityTestDB(t, ctx)
	service := identity.NewService(platformdb.NewTxManager(db))
	member := testworld.Actor{TenantID: "member-login-scenarios", MemberID: "member"}
	seedIdentityTenant(t, ctx, db, member.TenantID)
	seedIdentityMember(t, ctx, db, member.TenantID, member.MemberID, false)
	const issuer = "https://identity.example.test/ones"
	t.Run("browser-bound single use and expiry", func(t *testing.T) {
		attempt, err := service.StartMemberLogin(ctx, member.TenantID, issuer)
		mustIdentity(t, err)
		other, err := service.StartMemberLogin(ctx, member.TenantID, issuer)
		mustIdentity(t, err)
		_, err = service.ConsumeMemberLogin(ctx, attempt.State, other.BrowserToken)
		requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_login")
		stateDigest, browserDigest := sha256.Sum256([]byte(attempt.State)), sha256.Sum256([]byte(attempt.BrowserToken))
		var storedBrowser []byte
		var row string
		mustIdentity(t, db.QueryRowContext(ctx, `SELECT browser_digest, row_to_json(a)::text FROM member_login_attempts a
			WHERE state_digest = $1`, stateDigest[:]).Scan(&storedBrowser, &row))
		encoded, err := json.Marshal(attempt)
		mustIdentity(t, err)
		if !bytes.Equal(storedBrowser, browserDigest[:]) || strings.Contains(row, attempt.State) || strings.Contains(row, attempt.BrowserToken) ||
			bytes.Contains(encoded, []byte(attempt.PKCEVerifier)) || bytes.Contains(encoded, []byte(attempt.BrowserToken)) {
			t.Fatal("login attempt exposed raw credentials")
		}
		if remaining := time.Until(attempt.ExpiresAt); remaining < 9*time.Minute || remaining > 10*time.Minute+time.Second {
			t.Fatalf("login attempt lifetime was %s", remaining)
		}
		type consumption struct {
			challenge identity.MemberLoginChallenge
			err       error
		}
		results := make(chan consumption, 2)
		for range 2 {
			go func() {
				challenge, err := service.ConsumeMemberLogin(ctx, attempt.State, attempt.BrowserToken)
				results <- consumption{challenge, err}
			}()
		}
		consumed := 0
		for range 2 {
			result := <-results
			if result.err != nil {
				requireIdentityError(t, result.err, http.StatusUnauthorized, "invalid_member_login")
				continue
			}
			consumed++
			challenge := result.challenge
			if challenge.TenantID != member.TenantID || challenge.Issuer != issuer || challenge.Nonce != attempt.Nonce || challenge.PKCEVerifier != attempt.PKCEVerifier {
				t.Fatal("consumed challenge was not scoped to the stored attempt")
			}
		}
		if consumed != 1 {
			t.Fatalf("single-use challenge was consumed %d times", consumed)
		}
		otherDigest := sha256.Sum256([]byte(other.State))
		_, err = db.ExecContext(ctx, `UPDATE member_login_attempts SET expires_at = clock_timestamp() - interval '1 second'
			WHERE state_digest = $1`, otherDigest[:])
		mustIdentity(t, err)
		_, err = service.ConsumeMemberLogin(ctx, other.State, other.BrowserToken)
		requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_login")
		_, err = service.StartMemberLogin(ctx, member.TenantID, issuer)
		mustIdentity(t, err)
		var oldCount int
		mustIdentity(t, db.QueryRowContext(ctx, `SELECT count(*) FROM member_login_attempts WHERE state_digest = $1`, otherDigest[:]).Scan(&oldCount))
		if oldCount != 0 {
			t.Fatal("expired login attempts were not pruned")
		}
	})
	t.Run("explicit cross-tenant membership, expiry and revocation", func(t *testing.T) {
		const subject, secondTenant, deniedTenant, linkedMember, otherMember = "external-UID-001", "s09-linked", "s09-denied", "linked-member", "other-member"
		_, err := db.ExecContext(ctx, `INSERT INTO tenants (id, name) VALUES ('s09-linked','Linked tenant'),('s09-denied','Denied tenant');
			WITH account AS (
				INSERT INTO users (id, name) VALUES ('019b76da-a806-7a87-858d-5ed207400001','Same name is insufficient') RETURNING id
			)
			INSERT INTO tenant_members (tenant_id,id,user_id) SELECT 's09-denied','other-member',id FROM account`)
		mustIdentity(t, err)
		_, err = db.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id, id, user_id)
			SELECT $1, $2, user_id FROM tenant_members WHERE tenant_id = $3 AND id = $4`, secondTenant, linkedMember, member.TenantID, member.MemberID)
		mustIdentity(t, err)
		_, err = service.CreateMemberSession(ctx, member.TenantID, issuer, subject, identity.MemberSessionProvider{})
		requireIdentityError(t, err, http.StatusForbidden, "member_identity_not_bound")
		mustIdentity(t, service.BindMemberOIDC(ctx, member.TenantID, member.MemberID, issuer, subject))
		mustIdentity(t, service.BindMemberOIDC(ctx, secondTenant, linkedMember, issuer, subject))
		err = service.BindMemberOIDC(ctx, deniedTenant, otherMember, issuer, subject)
		requireIdentityError(t, err, http.StatusConflict, "member_identity_conflict")
		_, err = service.CreateMemberSession(ctx, deniedTenant, issuer, subject, identity.MemberSessionProvider{})
		requireIdentityError(t, err, http.StatusForbidden, "member_identity_not_bound")
		_, err = service.CreateMemberSession(ctx, member.TenantID, issuer+"/", subject, identity.MemberSessionProvider{})
		requireIdentityError(t, err, http.StatusForbidden, "member_identity_not_bound")
		_, err = service.CreateMemberSession(ctx, member.TenantID, issuer, strings.ToLower(subject), identity.MemberSessionProvider{})
		requireIdentityError(t, err, http.StatusForbidden, "member_identity_not_bound")
		credential, err := service.CreateMemberSession(ctx, member.TenantID, issuer, subject, identity.MemberSessionProvider{})
		mustIdentity(t, err)
		other, err := service.CreateMemberSession(ctx, secondTenant, issuer, subject, identity.MemberSessionProvider{})
		mustIdentity(t, err)
		active, err := service.ResolveMemberSession(ctx, other.Token)
		mustIdentity(t, err)
		if credential.TenantID != member.TenantID || credential.MemberID != member.MemberID || active.TenantID != secondTenant ||
			active.MemberID != linkedMember || active.Name != credential.Name || credential.Token == other.Token {
			t.Fatal("same bound identity produced sessions outside selected memberships")
		}
		if remaining := time.Until(credential.ExpiresAt); remaining < 8*time.Hour-time.Minute || remaining > 8*time.Hour+time.Second {
			t.Fatalf("member session lifetime was %s", remaining)
		}
		digest := sha256.Sum256([]byte(credential.Token))
		var row string
		mustIdentity(t, db.QueryRowContext(ctx, `SELECT row_to_json(s)::text FROM member_sessions s WHERE digest = $1`, digest[:]).Scan(&row))
		encoded, err := json.Marshal(credential)
		mustIdentity(t, err)
		if strings.Contains(row, credential.Token) || bytes.Contains(encoded, []byte(credential.Token)) {
			t.Fatal("member session exposed the raw login token")
		}
		mustIdentity(t, service.RevokeMemberSession(ctx, credential.Token))
		mustIdentity(t, service.RevokeMemberSession(ctx, credential.Token))
		_, err = service.ResolveMemberSession(ctx, credential.Token)
		requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
		_, err = service.ResolveMemberSession(ctx, other.Token)
		mustIdentity(t, err)
		otherDigest := sha256.Sum256([]byte(other.Token))
		_, err = db.ExecContext(ctx, `UPDATE member_sessions SET expires_at = clock_timestamp() - interval '1 second'
			WHERE digest = $1`, otherDigest[:])
		mustIdentity(t, err)
		_, err = service.ResolveMemberSession(ctx, other.Token)
		requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
		fresh, err := service.CreateMemberSession(ctx, secondTenant, issuer, subject, identity.MemberSessionProvider{})
		mustIdentity(t, err)
		_, err = db.ExecContext(ctx, `UPDATE tenant_members SET disabled_at = clock_timestamp()
			WHERE tenant_id = $1 AND id = $2`, secondTenant, linkedMember)
		mustIdentity(t, err)
		_, err = service.CreateMemberSession(ctx, secondTenant, issuer, subject, identity.MemberSessionProvider{})
		requireIdentityError(t, err, http.StatusForbidden, "member_identity_not_bound")
		_, err = service.ResolveMemberSession(ctx, fresh.Token)
		requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	})
}

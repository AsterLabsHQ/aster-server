package store_test

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/identityfixture"
)

func exerciseMemberSessions(t *testing.T, db *sql.DB, repo *store.Store, member store.Principal) {
	t.Helper()
	ctx := t.Context()
	const issuer = "https://identity.example.test/ones"
	t.Run("browser-bound single use and expiry", func(t *testing.T) {
		attempt, err := identityServiceForTest(repo).StartMemberLogin(ctx, member.TenantID, issuer)
		must(t, err)
		other, err := identityServiceForTest(repo).StartMemberLogin(ctx, member.TenantID, issuer)
		must(t, err)
		_, err = identityServiceForTest(repo).ConsumeMemberLogin(ctx, attempt.State, other.BrowserToken)
		requireDomainError(t, err, http.StatusUnauthorized, "invalid_member_login")
		stateDigest, browserDigest := sha256.Sum256([]byte(attempt.State)), sha256.Sum256([]byte(attempt.BrowserToken))
		var storedBrowser []byte
		var row string
		must(t, db.QueryRowContext(ctx, `SELECT browser_digest, row_to_json(a)::text FROM member_login_attempts a
			WHERE state_digest = $1`, stateDigest[:]).Scan(&storedBrowser, &row))
		encoded, err := json.Marshal(attempt)
		must(t, err)
		if !bytes.Equal(storedBrowser, browserDigest[:]) || strings.Contains(row, attempt.State) || strings.Contains(row, attempt.BrowserToken) ||
			bytes.Contains(encoded, []byte(attempt.PKCEVerifier)) || bytes.Contains(encoded, []byte(attempt.BrowserToken)) {
			t.Fatal("login attempt exposed raw credentials")
		}
		if remaining := time.Until(attempt.ExpiresAt); remaining < 9*time.Minute || remaining > 10*time.Minute+time.Second {
			t.Fatalf("login attempt lifetime was %s", remaining)
		}
		type consumption struct {
			challenge identityfixture.MemberLoginChallenge
			err       error
		}
		results := make(chan consumption, 2)
		for range 2 {
			go func() {
				challenge, err := identityServiceForTest(repo).ConsumeMemberLogin(ctx, attempt.State, attempt.BrowserToken)
				results <- consumption{challenge, err}
			}()
		}
		consumed := 0
		for range 2 {
			result := <-results
			if result.err != nil {
				requireDomainError(t, result.err, http.StatusUnauthorized, "invalid_member_login")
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
		must(t, err)
		_, err = identityServiceForTest(repo).ConsumeMemberLogin(ctx, other.State, other.BrowserToken)
		requireDomainError(t, err, http.StatusUnauthorized, "invalid_member_login")
		_, err = identityServiceForTest(repo).StartMemberLogin(ctx, member.TenantID, issuer)
		must(t, err)
		var oldCount int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM member_login_attempts WHERE state_digest = $1`, otherDigest[:]).Scan(&oldCount))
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
		must(t, err)
		_, err = db.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id, id, user_id)
			SELECT $1, $2, user_id FROM tenant_members WHERE tenant_id = $3 AND id = $4`, secondTenant, linkedMember, member.TenantID, member.MemberID)
		must(t, err)
		_, err = identityServiceForTest(repo).CreateMemberSession(ctx, member.TenantID, issuer, subject, identityfixture.MemberSessionProvider{})
		requireDomainError(t, err, http.StatusForbidden, "member_identity_not_bound")
		must(t, identityServiceForTest(repo).BindMemberOIDC(ctx, member.TenantID, member.MemberID, issuer, subject))
		must(t, identityServiceForTest(repo).BindMemberOIDC(ctx, secondTenant, linkedMember, issuer, subject))
		err = identityServiceForTest(repo).BindMemberOIDC(ctx, deniedTenant, otherMember, issuer, subject)
		requireDomainError(t, err, http.StatusConflict, "member_identity_conflict")
		_, err = identityServiceForTest(repo).CreateMemberSession(ctx, deniedTenant, issuer, subject, identityfixture.MemberSessionProvider{})
		requireDomainError(t, err, http.StatusForbidden, "member_identity_not_bound")
		_, err = identityServiceForTest(repo).CreateMemberSession(ctx, member.TenantID, issuer+"/", subject, identityfixture.MemberSessionProvider{})
		requireDomainError(t, err, http.StatusForbidden, "member_identity_not_bound")
		_, err = identityServiceForTest(repo).CreateMemberSession(ctx, member.TenantID, issuer, strings.ToLower(subject), identityfixture.MemberSessionProvider{})
		requireDomainError(t, err, http.StatusForbidden, "member_identity_not_bound")
		credential, err := identityServiceForTest(repo).CreateMemberSession(ctx, member.TenantID, issuer, subject, identityfixture.MemberSessionProvider{})
		must(t, err)
		other, err := identityServiceForTest(repo).CreateMemberSession(ctx, secondTenant, issuer, subject, identityfixture.MemberSessionProvider{})
		must(t, err)
		active, err := identityServiceForTest(repo).ResolveMemberSession(ctx, other.Token)
		must(t, err)
		if credential.TenantID != member.TenantID || credential.MemberID != member.MemberID || active.TenantID != secondTenant ||
			active.MemberID != linkedMember || active.Name != credential.Name || credential.Token == other.Token {
			t.Fatal("same bound identity produced sessions outside selected memberships")
		}
		if remaining := time.Until(credential.ExpiresAt); remaining < 8*time.Hour-time.Minute || remaining > 8*time.Hour+time.Second {
			t.Fatalf("member session lifetime was %s", remaining)
		}
		digest := sha256.Sum256([]byte(credential.Token))
		var row string
		must(t, db.QueryRowContext(ctx, `SELECT row_to_json(s)::text FROM member_sessions s WHERE digest = $1`, digest[:]).Scan(&row))
		encoded, err := json.Marshal(credential)
		must(t, err)
		if strings.Contains(row, credential.Token) || bytes.Contains(encoded, []byte(credential.Token)) {
			t.Fatal("member session exposed the raw login token")
		}
		must(t, identityServiceForTest(repo).RevokeMemberSession(ctx, credential.Token))
		must(t, identityServiceForTest(repo).RevokeMemberSession(ctx, credential.Token))
		_, err = identityServiceForTest(repo).ResolveMemberSession(ctx, credential.Token)
		requireDomainError(t, err, http.StatusUnauthorized, "invalid_member_session")
		_, err = identityServiceForTest(repo).ResolveMemberSession(ctx, other.Token)
		must(t, err)
		otherDigest := sha256.Sum256([]byte(other.Token))
		_, err = db.ExecContext(ctx, `UPDATE member_sessions SET expires_at = clock_timestamp() - interval '1 second'
			WHERE digest = $1`, otherDigest[:])
		must(t, err)
		_, err = identityServiceForTest(repo).ResolveMemberSession(ctx, other.Token)
		requireDomainError(t, err, http.StatusUnauthorized, "invalid_member_session")
		fresh, err := identityServiceForTest(repo).CreateMemberSession(ctx, secondTenant, issuer, subject, identityfixture.MemberSessionProvider{})
		must(t, err)
		_, err = db.ExecContext(ctx, `UPDATE tenant_members SET disabled_at = clock_timestamp()
			WHERE tenant_id = $1 AND id = $2`, secondTenant, linkedMember)
		must(t, err)
		_, err = identityServiceForTest(repo).CreateMemberSession(ctx, secondTenant, issuer, subject, identityfixture.MemberSessionProvider{})
		requireDomainError(t, err, http.StatusForbidden, "member_identity_not_bound")
		_, err = identityServiceForTest(repo).ResolveMemberSession(ctx, fresh.Token)
		requireDomainError(t, err, http.StatusUnauthorized, "invalid_member_session")
	})
}

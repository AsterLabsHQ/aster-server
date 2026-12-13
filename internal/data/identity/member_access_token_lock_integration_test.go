package identity_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	identitydata "github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestMemberAccessTokenRevocationAndSuspensionLockOrderOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	identities := identitydata.NewService(platformdb.NewTxManager(db))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	createAgent := func(t *testing.T, ctx context.Context, name string) testworld.Actor {
		t.Helper()
		member, err := identities.CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identitybiz.CreateTenantMemberInput{Kind: identitydata.MemberKindAgent, Name: name})
		mustIdentity(t, err)
		return testworld.Actor{TenantID: member.TenantID, MemberID: member.ID}
	}
	for _, test := range []struct {
		name        string
		revokeFirst bool
	}{
		{name: "suspension first rejects revocation"},
		{name: "revocation first commits before suspension", revokeFirst: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			operator := createAgent(t, ctx, "Token administrator")
			target := createAgent(t, ctx, "Token owner")
			mustIdentity(t, identityfixture.BootstrapTenantAdmin(ctx, db, operator.TenantID, operator.MemberID))
			token, err := identities.IssueMemberAccessToken(ctx, identitySubjectForTest(admin), target.MemberID, identitybiz.IssueMemberAccessTokenInput{Name: "automation"})
			mustIdentity(t, err)

			barrier, err := db.BeginTx(ctx, nil)
			mustIdentity(t, err)
			defer barrier.Rollback()
			var blocker int
			if test.revokeFirst {
				mustIdentity(t, barrier.QueryRowContext(ctx, `SELECT pg_backend_pid()
					FROM member_access_tokens WHERE (tenant_id,member_id,id)=($1,$2,$3) FOR UPDATE`,
					target.TenantID, target.MemberID, token.ID).Scan(&blocker))
			} else {
				mustIdentity(t, barrier.QueryRowContext(ctx, `SELECT pg_backend_pid()
					FROM tenant_members WHERE (tenant_id,id)=($1,$2) FOR UPDATE`,
					operator.TenantID, operator.MemberID).Scan(&blocker))
			}

			revoke := func() <-chan error {
				result := make(chan error, 1)
				go func() {
					result <- identities.RevokeMemberAccessToken(ctx, identitySubjectForTest(operator), target.MemberID, token.ID)
				}()
				return result
			}
			suspend := func() <-chan error {
				result := make(chan error, 1)
				go func() {
					_, err := identities.SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, operator.MemberID, false)
					result <- err
				}()
				return result
			}
			wait := func(pid int, finished <-chan error, fragment string) int {
				t.Helper()
				ticker := time.NewTicker(15 * time.Millisecond)
				defer ticker.Stop()
				for {
					var next int
					var query string
					mustIdentity(t, db.QueryRowContext(ctx, `SELECT COALESCE(waiter.pid,0),COALESCE(waiter.query,'')
						FROM (SELECT 1) singleton LEFT JOIN LATERAL (
							SELECT pid,query FROM pg_stat_activity WHERE $1::integer=ANY(pg_blocking_pids(pid))
							ORDER BY pid LIMIT 1
						) waiter ON true`, pid).Scan(&next, &query))
					if next != 0 {
						if !strings.Contains(query, fragment) {
							t.Fatalf("operation blocked on the wrong database lock: %s", query)
						}
						return next
					}
					select {
					case err := <-finished:
						t.Fatalf("operation did not wait for the authority lock: %v", err)
					case <-ctx.Done():
						t.Fatalf("waiting for operation requesting %q: %v", fragment, ctx.Err())
					case <-ticker.C:
					}
				}
			}
			var revoked, suspended <-chan error
			if test.revokeFirst {
				revoked = revoke()
				pid := wait(blocker, revoked, "UPDATE member_access_tokens")
				suspended = suspend()
				wait(pid, suspended, "FROM tenants")
			} else {
				suspended = suspend()
				pid := wait(blocker, suspended, "FOR NO KEY UPDATE OF m")
				revoked = revoke()
				wait(pid, revoked, "FROM tenants")
			}
			mustIdentity(t, barrier.Commit())

			mustIdentity(t, <-suspended)
			if test.revokeFirst {
				mustIdentity(t, <-revoked)
			} else {
				requireIdentityError(t, <-revoked, http.StatusForbidden, "tenant_admin_required")
			}
			tokens, err := identities.MemberAccessTokens(ctx, identitySubjectForTest(admin), target.MemberID)
			mustIdentity(t, err)
			if len(tokens) != 1 || tokens[0].ID != token.ID || (tokens[0].RevokedAt != nil) != test.revokeFirst {
				t.Fatalf("the token does not reflect the authorization lock order: %+v", tokens)
			}
		})
	}
}

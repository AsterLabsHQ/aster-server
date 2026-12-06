package store_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/identityfixture"
)

func TestMemberAccessTokenRevocationAndSuspensionLockOrderOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	createAgent := func(t *testing.T, ctx context.Context, name string) store.Principal {
		t.Helper()
		member, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, identityfixture.CreateTenantMemberInput{Kind: identityfixture.MemberKindAgent, Name: name})
		must(t, err)
		return store.Principal{TenantID: member.TenantID, MemberID: member.ID}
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
			must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, operator.TenantID, operator.MemberID))
			token, err := identityServiceForTest(repo).IssueMemberAccessToken(ctx, identitySubjectForTest(admin), target.MemberID, identityfixture.IssueMemberAccessTokenInput{Name: "automation"})
			must(t, err)

			barrier, err := db.BeginTx(ctx, nil)
			must(t, err)
			defer barrier.Rollback()
			var blocker int
			if test.revokeFirst {
				must(t, barrier.QueryRowContext(ctx, `SELECT pg_backend_pid()
					FROM member_access_tokens WHERE (tenant_id,member_id,id)=($1,$2,$3) FOR UPDATE`,
					target.TenantID, target.MemberID, token.ID).Scan(&blocker))
			} else {
				must(t, barrier.QueryRowContext(ctx, `SELECT pg_backend_pid()
					FROM tenant_members WHERE (tenant_id,id)=($1,$2) FOR UPDATE`,
					operator.TenantID, operator.MemberID).Scan(&blocker))
			}

			revoke := func() <-chan error {
				result := make(chan error, 1)
				go func() {
					result <- identityServiceForTest(repo).RevokeMemberAccessToken(ctx, identitySubjectForTest(operator), target.MemberID, token.ID)
				}()
				return result
			}
			suspend := func() <-chan error {
				result := make(chan error, 1)
				go func() {
					_, err := identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, operator.MemberID, false)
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
					must(t, db.QueryRowContext(ctx, `SELECT COALESCE(waiter.pid,0),COALESCE(waiter.query,'')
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
				pid := wait(blocker, suspended, "UPDATE tenant_members")
				revoked = revoke()
				wait(pid, revoked, "FROM tenants")
			}
			must(t, barrier.Commit())

			must(t, <-suspended)
			if test.revokeFirst {
				must(t, <-revoked)
			} else {
				requireDomainError(t, <-revoked, http.StatusForbidden, "tenant_admin_required")
			}
			tokens, err := identityServiceForTest(repo).MemberAccessTokens(ctx, identitySubjectForTest(admin), target.MemberID)
			must(t, err)
			if len(tokens) != 1 || tokens[0].ID != token.ID || (tokens[0].RevokedAt != nil) != test.revokeFirst {
				t.Fatalf("the token does not reflect the authorization lock order: %+v", tokens)
			}
		})
	}
}

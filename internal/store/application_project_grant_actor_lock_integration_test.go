package store_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/identityfixture"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func TestApplicationProjectGrantWritesSerializeActorAuthorityOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	scopes := []string{store.ApplicationScopeProjectsRead}
	app, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.CreateApplicationInput{Name: "授权并发测试", Scopes: scopes})
	must(t, err)
	installation, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	installationID := installation.Installation.ID
	for index, test := range []struct {
		name        string
		revokeSQL   string
		waitingOn   string
		revokeQuery string
		removeGrant bool
	}{
		{
			name: "account suspension",
			revokeSQL: `UPDATE users SET status='suspended', suspended_at=clock_timestamp()
				WHERE id=(SELECT user_id FROM tenant_members WHERE (tenant_id,id)=($1,$2))`,
			waitingOn: "FOR SHARE OF account", revokeQuery: "UPDATE users",
		},
		{
			name:        "tenant administrator revocation",
			revokeSQL:   `DELETE FROM tenant_admins WHERE (tenant_id,member_id)=($1,$2)`,
			waitingOn:   "FROM tenant_admins",
			revokeQuery: "DELETE FROM tenant_admins",
			removeGrant: true,
		},
	} {
		for order, grantFirst := range []bool{false, true} {
			name := test.name + " commits first"
			if grantFirst {
				name = "grant mutation commits before " + test.name
			}
			t.Run(name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				member, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(owner), owner.RequestID, identityfixture.CreateTenantMemberInput{
					Kind: identityfixture.MemberKindHuman, Name: "授权管理者",
					Login: fmt.Sprintf("grant-operator-%d-%d", index, order),
				})
				must(t, err)
				actor := store.Principal{TenantID: owner.TenantID, MemberID: member.ID}
				must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, actor.TenantID, actor.MemberID))
				project, err := createProjectInOwnSpace(repo, ctx, owner, store.CreateProjectInput{Name: name})
				must(t, err)
				_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, actor.MemberID, "admin")
				must(t, err)
				if test.removeGrant {
					_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, installationID, project.ID, "viewer")
					must(t, err)
				}

				write := func() <-chan error {
					done := make(chan error, 1)
					go func() {
						if test.removeGrant {
							done <- openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(actor), actor.RequestID, installationID, project.ID)
							return
						}
						_, err := openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(actor), actor.RequestID, installationID, project.ID, "viewer")
						done <- err
					}()
					return done
				}
				blockingTx, err := db.BeginTx(ctx, nil)
				must(t, err)
				defer blockingTx.Rollback()
				var blocker int
				if grantFirst {
					must(t, blockingTx.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM application_installations
						WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, owner.TenantID, installationID).Scan(&blocker))
					grant := write()
					grantPID := waitForBlockedDraftOperation(t, ctx, db, blocker, "FROM application_installations", grant)
					revoked := make(chan error, 1)
					go func() {
						_, err := db.ExecContext(ctx, test.revokeSQL, actor.TenantID, actor.MemberID)
						revoked <- err
					}()
					waitForBlockedDraftOperation(t, ctx, db, grantPID, test.revokeQuery, revoked)
					must(t, blockingTx.Commit())
					must(t, <-grant)
					must(t, <-revoked)
				} else {
					must(t, blockingTx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&blocker))
					result, err := blockingTx.ExecContext(ctx, test.revokeSQL, actor.TenantID, actor.MemberID)
					must(t, err)
					changed, err := result.RowsAffected()
					must(t, err)
					if changed != 1 {
						t.Fatalf("expected a single actor authority change, got %d", changed)
					}
					grant := write()
					waitForBlockedDraftOperation(t, ctx, db, blocker, test.waitingOn, grant)
					must(t, blockingTx.Commit())
					requireDomainError(t, <-grant, http.StatusForbidden, "tenant_admin_required")
				}

				grants, err := openPlatformTestService(repo).ApplicationProjectGrants(ctx, openPlatformSubject(owner), installationID)
				must(t, err)
				hasGrant := false
				for _, grant := range grants {
					if grant.ProjectID == project.ID {
						if grant.Role != "viewer" {
							t.Fatalf("unexpected project grant role: %+v", grant)
						}
						hasGrant = true
					}
				}
				if hasGrant != (grantFirst != test.removeGrant) {
					t.Fatalf("the installation's project access disagrees with commit order: %+v", grants)
				}
			})
		}
	}
}

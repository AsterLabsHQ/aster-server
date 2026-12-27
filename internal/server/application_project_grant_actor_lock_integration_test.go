package server_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	identitydata "github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestApplicationProjectGrantWritesSerializeActorAuthorityOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	identities := newIdentityTestService(db)
	definitions := newDefinitionTestService(db, identities)
	platform := newOpenPlatformTestService(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	scopes := []string{openplatformbiz.ApplicationScopeProjectsRead}
	app, err := platform.CreateApplication(ctx, identityTestSubject(t, owner), owner.RequestID, openplatformbiz.CreateApplicationInput{Name: "授权并发测试", Scopes: scopes})
	must(t, err)
	installation, err := platform.InstallApplication(ctx, identityTestSubject(t, owner), owner.RequestID, openplatformbiz.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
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
				member, err := identities.CreateTenantMember(ctx, identityTestSubject(t, owner), owner.RequestID, identitybiz.CreateTenantMemberInput{
					Kind: identitydata.MemberKindHuman, Name: "授权管理者",
					Login: fmt.Sprintf("grant-operator-%d-%d", index, order),
				})
				must(t, err)
				actor := testworld.Actor{TenantID: owner.TenantID, MemberID: member.ID}
				must(t, identityfixture.BootstrapTenantAdmin(ctx, db, actor.TenantID, actor.MemberID))
				space, err := definitions.CreateSpace(ctx, definitionActorForAPITest(t, owner), name)
				must(t, err)
				project, err := definitions.CreateProject(ctx, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID})
				must(t, err)
				_, err = definitions.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, actor.MemberID, "admin")
				must(t, err)
				if test.removeGrant {
					_, err = platform.PutApplicationProjectGrant(ctx, identityTestSubject(t, owner), owner.RequestID, installationID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
					must(t, err)
				}

				write := func() <-chan error {
					done := make(chan error, 1)
					go func() {
						if test.removeGrant {
							done <- platform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, actor), actor.RequestID, installationID, project.ID)
							return
						}
						_, err := platform.PutApplicationProjectGrant(ctx, identityTestSubject(t, actor), actor.RequestID, installationID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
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
					grantPID := pgfixture.WaitForBlockedStatement(t, ctx, db, blocker, "FROM application_installations", grant)
					revoked := make(chan error, 1)
					go func() {
						_, err := db.ExecContext(ctx, test.revokeSQL, actor.TenantID, actor.MemberID)
						revoked <- err
					}()
					pgfixture.WaitForBlockedStatement(t, ctx, db, grantPID, test.revokeQuery, revoked)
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
					pgfixture.WaitForBlockedStatement(t, ctx, db, blocker, test.waitingOn, grant)
					must(t, blockingTx.Commit())
					blocked, ok := errs.As(<-grant)
					if !ok || blocked.Status != http.StatusForbidden || blocked.Code != "tenant_admin_required" {
						t.Fatalf("unexpected grant error after actor revocation: %v", blocked)
					}
				}

				grants, err := platform.ApplicationProjectGrants(ctx, identityTestSubject(t, owner), installationID)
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

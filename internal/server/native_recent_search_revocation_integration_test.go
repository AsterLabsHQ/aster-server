package server_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/searchfixture"
)

func TestRecentSearchMarkSerializesRevocationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	db.SetMaxOpenConns(8)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}

	for _, department := range []bool{false, true} {
		source := "project membership"
		if department {
			source = "department inherited project view"
		}
		for _, markFirst := range []bool{false, true} {
			order := "revocation commits first"
			if markFirst {
				order = "mark commits first"
			}
			t.Run(source+"/"+order, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
				defer cancel()
				project := newSearchAcceptanceProject(t, repo, admin, source+" "+order, projectfixture.SampleDefinition())
				_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "viewer")
				must(t, err)
				record := searchFixtureRecord(t, repo, admin, project.ID, workitemmodel.CreateWorkItemInput{
					TypeID: "bug", Title: "最近访问撤权并发",
				})
				ref := searchfixture.RecentSearchItemRef{Kind: "work_item", ProjectID: project.ID, ID: record.ID}
				revoke := func() error {
					return repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID)
				}
				pinRevoke := "SELECT pg_backend_pid() FROM project_members WHERE (tenant_id,project_id,member_id)=($1,$2,$3) FOR UPDATE"
				pinArgs := []any{admin.TenantID, project.ID, member.MemberID}
				revokeWait := "DELETE FROM project_members"
				markWait := "FOR UPDATE OF p, m"
				if department {
					directory, err := repo.Identity.OrganizationDirectory(ctx, identityTestSubject(t, admin))
					must(t, err)
					definitions := []identityfixture.OrganizationDepartmentInput{{
						Key: "recent-search-authorization", Name: "最近访问权限部门", Active: true,
						MemberIDs: []string{member.MemberID},
					}}
					directory, err = repo.Identity.ReplaceOrganizationDirectory(ctx, identityTestSubject(t, admin), admin.RequestID, identityfixture.OrganizationDirectoryInput{
						Revision: directory.Revision, Departments: definitions,
					})
					must(t, err)
					departments := []string{directory.Departments[0].ID}
					group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
						Name: "最近访问部门授权 " + order, DepartmentIDs: &departments,
					})
					must(t, err)
					view, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
						Name: "最近访问部门视图", TypeID: "bug", Visibility: "shared", Mode: "list",
						Access: &viewsmodel.ViewAccessSettings{
							Mode: "restricted", GroupGrants: []viewsmodel.ViewAccessGroupGrant{{GroupID: group.ID, Role: "viewer"}},
						},
					})
					must(t, err)
					ref = searchfixture.RecentSearchItemRef{Kind: "view", ProjectID: project.ID, ID: view.ID}
					definitions[0].MemberIDs = []string{}
					revoke = func() error {
						_, err := repo.Identity.ReplaceOrganizationDirectory(ctx, identityTestSubject(t, admin), admin.RequestID, identityfixture.OrganizationDirectoryInput{
							Revision: directory.Revision, Departments: definitions,
						})
						return err
					}
					pinRevoke = "SELECT pg_backend_pid() FROM tenant_organization_directories WHERE tenant_id=$1 FOR UPDATE"
					pinArgs = []any{admin.TenantID}
					revokeWait = "INSERT INTO tenant_organization_directories"
					markWait = "FOR NO KEY UPDATE"
				}

				const target = " FROM search_recent_items WHERE (tenant_id,member_id,project_id,object_kind,object_id)=($1,$2,$3,$4,$5)"
				args := []any{member.TenantID, member.MemberID, ref.ProjectID, ref.Kind, ref.ID}
				readTimestamp := func() time.Time {
					t.Helper()
					var stamp time.Time
					must(t, db.QueryRowContext(ctx, "SELECT accessed_at"+target, args...).Scan(&stamp))
					return stamp
				}
				mark := func() error { return recordRecentSearchItemNative(repo, ctx, member, ref) }
				must(t, mark())
				before := readTimestamp()
				begin := func(operation func() error) <-chan error {
					done := make(chan error, 1)
					go func() { done <- operation() }()
					return done
				}

				pin, err := db.BeginTx(ctx, nil)
				must(t, err)
				defer pin.Rollback()
				var blocker int
				if markFirst {
					must(t, pin.QueryRowContext(ctx, "SELECT pg_backend_pid()"+target+" FOR UPDATE", args...).Scan(&blocker))
					marked := begin(mark)
					// PostgreSQL can truncate the query before the upsert body.
					marker := pgfixture.WaitForBlockedStatement(t, ctx, db, blocker, "WITH search_authorized_projects", marked)
					revoked := begin(revoke)
					pgfixture.WaitForBlockedStatement(t, ctx, db, marker, markWait, revoked)
					must(t, pin.Commit())
					must(t, <-marked)
					must(t, <-revoked)
				} else {
					must(t, pin.QueryRowContext(ctx, pinRevoke, pinArgs...).Scan(&blocker))
					revoked := begin(revoke)
					revoker := pgfixture.WaitForBlockedStatement(t, ctx, db, blocker, revokeWait, revoked)
					marked := begin(mark)
					pgfixture.WaitForBlockedStatement(t, ctx, db, revoker, "FOR SHARE", marked)
					must(t, pin.Commit())
					must(t, <-revoked)
					requireDomainError(t, <-marked, http.StatusNotFound, "recent_item_not_found")
				}
				after := readTimestamp()
				if markFirst && !after.After(before) || !markFirst && !after.Equal(before) {
					t.Fatalf("recent timestamp changed inconsistently with commit order: before %s after %s", before, after)
				}
				requireDomainError(t, mark(), http.StatusNotFound, "recent_item_not_found")
				items, err := recentSearchItemsNative(t, repo, ctx, member)
				must(t, err)
				assertRecentSearchIDs(t, items)
			})
		}
	}
}

func TestRecentSearchMarkSharesSessionIssuanceLockOrderOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	const password = "recent search fixture password"
	setup, err := repo.Identity.OperatorPasswordSetup(ctx, member.TenantID, member.MemberID)
	must(t, err)
	_, err = repo.Identity.CompleteMemberPasswordSetup(ctx, member.TenantID, setup.Token, password)
	must(t, err)
	project := newSearchAcceptanceProject(t, repo, admin, "最近访问与登录锁顺序", projectfixture.SampleDefinition())
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "viewer")
	must(t, err)
	record := searchFixtureRecord(t, repo, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "并发登录下的最近访问",
	})
	ref := searchfixture.RecentSearchItemRef{Kind: "work_item", ProjectID: project.ID, ID: record.ID}

	pin, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer pin.Rollback()
	var blocker int
	must(t, pin.QueryRowContext(ctx, `SELECT pg_backend_pid()
		FROM tenant_members member JOIN users account ON member.user_id=account.id
		WHERE (member.tenant_id,member.id)=($1,$2) FOR NO KEY UPDATE OF account`, member.TenantID, member.MemberID).Scan(&blocker))
	login := make(chan error, 1)
	go func() {
		_, err := repo.Identity.PasswordLogin(ctx, member.TenantID, identityfixture.PasswordLoginInput{Login: setup.Login, Password: password})
		login <- err
	}()
	session := pgfixture.WaitForBlockedStatement(t, ctx, db, blocker, "FROM users WHERE id=$1 FOR NO KEY UPDATE", login)
	marked := make(chan error, 1)
	go func() { marked <- recordRecentSearchItemNative(repo, ctx, member, ref) }()
	pgfixture.WaitForBlockedStatement(t, ctx, db, session, "FOR SHARE OF member", marked)
	must(t, pin.Commit())
	must(t, <-login)
	must(t, <-marked)
	items, err := recentSearchItemsNative(t, repo, ctx, member)
	must(t, err)
	assertRecentSearchIDs(t, items, record.ID)
}

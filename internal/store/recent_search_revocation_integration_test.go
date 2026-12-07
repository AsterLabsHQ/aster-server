package store_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/identityfixture"
	"ones.local/backend/internal/testworld/searchfixture"
)

func TestRecentSearchMarkSerializesRevocationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	db.SetMaxOpenConns(8)
	repo := newSearchTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}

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
				project := newSearchAcceptanceProject(t, repo, admin, source+" "+order, sampleProjectDefinition())
				_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "viewer")
				must(t, err)
				record := searchFixtureRecord(t, repo, admin, project.ID, store.CreateRecordInput{
					TypeID: "bug", Title: "最近访问撤权并发",
				})
				ref := searchfixture.RecentSearchItemRef{Kind: "work_item", ProjectID: project.ID, ID: record.ID}
				revoke := func() error {
					return definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID)
				}
				pinRevoke := "SELECT pg_backend_pid() FROM project_members WHERE (tenant_id,project_id,member_id)=($1,$2,$3) FOR UPDATE"
				pinArgs := []any{admin.TenantID, project.ID, member.MemberID}
				revokeWait := "DELETE FROM project_members"
				markWait := "FOR UPDATE OF p, m"
				if department {
					directory, err := identityServiceForTest(repo).OrganizationDirectory(ctx, identitySubjectForTest(admin))
					must(t, err)
					definitions := []identityfixture.OrganizationDepartmentInput{{
						Key: "recent-search-authorization", Name: "最近访问权限部门", Active: true,
						MemberIDs: []string{member.MemberID},
					}}
					directory, err = identityServiceForTest(repo).ReplaceOrganizationDirectory(ctx, identitySubjectForTest(admin), admin.RequestID, identityfixture.OrganizationDirectoryInput{
						Revision: directory.Revision, Departments: definitions,
					})
					must(t, err)
					departments := []string{directory.Departments[0].ID}
					group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
						Name: "最近访问部门授权 " + order, DepartmentIDs: &departments,
					})
					must(t, err)
					view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
						Name: "最近访问部门视图", TypeID: "bug", Visibility: "shared", Mode: "list",
						Access: &store.ViewAccessSettings{
							Mode: "restricted", GroupGrants: []store.ViewAccessGroupGrant{{GroupID: group.ID, Role: "viewer"}},
						},
					})
					must(t, err)
					ref = searchfixture.RecentSearchItemRef{Kind: "view", ProjectID: project.ID, ID: view.ID}
					definitions[0].MemberIDs = []string{}
					revoke = func() error {
						_, err := identityServiceForTest(repo).ReplaceOrganizationDirectory(ctx, identitySubjectForTest(admin), admin.RequestID, identityfixture.OrganizationDirectoryInput{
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
				mark := func() error { return recordRecentSearchItem(repo, ctx, member, ref) }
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
					marker := waitForBlockedDraftOperation(t, ctx, db, blocker, "WITH search_authorized_projects", marked)
					revoked := begin(revoke)
					waitForBlockedDraftOperation(t, ctx, db, marker, markWait, revoked)
					must(t, pin.Commit())
					must(t, <-marked)
					must(t, <-revoked)
				} else {
					must(t, pin.QueryRowContext(ctx, pinRevoke, pinArgs...).Scan(&blocker))
					revoked := begin(revoke)
					revoker := waitForBlockedDraftOperation(t, ctx, db, blocker, revokeWait, revoked)
					marked := begin(mark)
					waitForBlockedDraftOperation(t, ctx, db, revoker, "FOR SHARE", marked)
					must(t, pin.Commit())
					must(t, <-revoked)
					requireDomainError(t, <-marked, http.StatusNotFound, "recent_item_not_found")
				}
				after := readTimestamp()
				if markFirst && !after.After(before) || !markFirst && !after.Equal(before) {
					t.Fatalf("recent timestamp changed inconsistently with commit order: before %s after %s", before, after)
				}
				requireDomainError(t, mark(), http.StatusNotFound, "recent_item_not_found")
				items, err := recentSearchItems(repo, ctx, member)
				must(t, err)
				assertRecentSearchIDs(t, items)
			})
		}
	}
}

func TestRecentSearchMarkSharesSessionIssuanceLockOrderOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	db := openProjectModelTestDB(t, ctx)
	repo := newSearchTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	const issuer, subject = "https://issuer.example.test", "recent-search-member"
	must(t, identityServiceForTest(repo).BindMemberOIDC(ctx, member.TenantID, member.MemberID, issuer, subject))
	project := newSearchAcceptanceProject(t, repo, admin, "最近访问与登录锁顺序", sampleProjectDefinition())
	_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "viewer")
	must(t, err)
	record := searchFixtureRecord(t, repo, admin, project.ID, store.CreateRecordInput{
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
		_, err := identityServiceForTest(repo).CreateMemberSession(ctx, member.TenantID, issuer, subject, identityfixture.MemberSessionProvider{})
		login <- err
	}()
	session := waitForBlockedDraftOperation(t, ctx, db, blocker, "WITH member AS MATERIALIZED", login)
	marked := make(chan error, 1)
	go func() { marked <- recordRecentSearchItem(repo, ctx, member, ref) }()
	waitForBlockedDraftOperation(t, ctx, db, session, "FOR SHARE OF member", marked)
	must(t, pin.Commit())
	must(t, <-login)
	must(t, <-marked)
	items, err := recentSearchItems(repo, ctx, member)
	must(t, err)
	assertRecentSearchIDs(t, items, record.ID)
}

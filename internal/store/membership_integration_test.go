package store_test

import (
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
)

func exerciseProjectMembership(t *testing.T, db *sql.DB, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{TemplateID: "software", Name: "成员协作测试"})
	must(t, err)
	me, err := identityServiceForTest(repo).Me(ctx, identitySubjectForTest(admin))
	must(t, err)
	if me.ID != admin.MemberID || me.Name == "" {
		t.Fatalf("incorrect identity: %+v", me)
	}
	_, err = identityServiceForTest(repo).Me(ctx, identitySubjectForTest(store.Principal{TenantID: "outside", MemberID: admin.MemberID}))
	requireStatus(t, err, http.StatusForbidden)
	_, err = definitionServiceForTest(repo).ProjectMembers(ctx, definitionActorForTest(editor), project.ID)
	requireStatus(t, err, http.StatusNotFound)

	candidates, err := definitionServiceForTest(repo).MemberCandidates(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	if !slices.ContainsFunc(candidates, func(member definitionfixture.Member) bool { return member.ID == editor.MemberID }) ||
		slices.ContainsFunc(candidates, func(member definitionfixture.Member) bool { return member.ID == admin.MemberID }) {
		t.Fatalf("incorrect candidate list: %+v", candidates)
	}
	_, err = db.ExecContext(ctx, `INSERT INTO tenants (id, name) VALUES ('other-team', '其他组织')`)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id, id, user_id)
		SELECT 'other-team', 'outside-editor', user_id FROM tenant_members WHERE tenant_id = 'demo' AND id = 'zhou'`)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, "outside-editor", "editor")
	requireStatus(t, err, http.StatusNotFound)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, admin.MemberID, "viewer")
	requireStatus(t, err, http.StatusConflict)
	requireStatus(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, admin.MemberID), http.StatusConflict)

	member, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	if member.Role != "editor" || member.Name == "" {
		t.Fatalf("incorrect added member: %+v", member)
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	roster, err := definitionServiceForTest(repo).ProjectMembers(ctx, definitionActorForTest(editor), project.ID)
	must(t, err)
	if len(roster) != 2 {
		t.Fatalf("incorrect roster: %+v", roster)
	}
	_, err = definitionServiceForTest(repo).MemberCandidates(ctx, definitionActorForTest(editor), project.ID)
	requireStatus(t, err, http.StatusForbidden)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(editor), project.ID, "chen", "viewer")
	requireStatus(t, err, http.StatusForbidden)

	item, err := createRecordForTest(repo, ctx, editor, project.ID, store.CreateRecordInput{
		TypeID: "requirement", Title: "后台权限修订", AssigneeIDs: []string{editor.MemberID},
	}, "")
	must(t, err)
	requireStatus(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID), http.StatusConflict)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "viewer")
	must(t, err)
	_, err = createRecordForTest(repo, ctx, editor, project.ID, store.CreateRecordInput{TypeID: "requirement", Title: "只读不能新增"}, "")
	requireStatus(t, err, http.StatusForbidden)
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, item.ID, store.UpdateRecordInput{
		Revision: item.Revision, AssigneeIDs: []string{},
	})
	must(t, err)
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID))
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID))
	_, err = definitionServiceForTest(repo).ProjectMembers(ctx, definitionActorForTest(editor), project.ID)
	requireStatus(t, err, http.StatusNotFound)

	var eventCount, auditCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox
		WHERE tenant_id = $1 AND project_id = $2
		AND payload->'data'->>'memberId' = $3
		AND event_type IN ('project.member_added', 'project.member_role_changed', 'project.member_removed')`,
		admin.TenantID, project.ID, editor.MemberID).Scan(&eventCount))
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events
		WHERE tenant_id = $1 AND project_id = $2 AND resource_type = 'project_member'
		AND resource_id = $3 AND actor_member_id = $4`, admin.TenantID, project.ID, editor.MemberID, admin.MemberID).Scan(&auditCount))
	if eventCount != 3 || auditCount != 3 {
		t.Fatalf("expected each membership change once, got %d events and %d audits", eventCount, auditCount)
	}

	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "admin")
	must(t, err)
	results := make(chan error, 2)
	for _, actor := range []store.Principal{admin, editor} {
		go func() {
			results <- definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(actor), project.ID, actor.MemberID)
		}()
	}
	succeeded := 0
	for range 2 {
		err := <-results
		if err == nil {
			succeeded++
			continue
		}
		var domain *store.Error
		if !errors.As(err, &domain) || domain.Code != "last_project_admin" {
			t.Fatalf("unexpected concurrent member removal result: %v", err)
		}
	}
	if succeeded != 1 {
		t.Fatalf("expected one administrator to remain, got %d successful removals", succeeded)
	}
}

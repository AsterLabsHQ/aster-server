package definition_test

import (
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectMembershipAndRolesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	project, err := createDefinitionProject(ctx, repo, admin, configmodel.CreateProjectInput{TemplateID: "software", Name: "成员协作测试"})
	must(t, err)
	me, err := repo.Identity.Me(ctx, testSubject(admin))
	must(t, err)
	if me.ID != admin.MemberID || me.Name == "" {
		t.Fatalf("incorrect identity: %+v", me)
	}
	_, err = repo.Identity.Me(ctx, testSubject(testworld.Actor{TenantID: "outside", MemberID: admin.MemberID}))
	requireStatus(t, err, http.StatusForbidden)
	_, err = repo.Definition.ProjectMembers(ctx, definitionActorForTest(editor), project.ID)
	requireStatus(t, err, http.StatusNotFound)

	candidates, err := repo.Definition.MemberCandidates(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	if !slices.ContainsFunc(candidates, func(member definitionfixture.Member) bool {
		return member.ID == editor.MemberID && member.Kind == "human"
	}) ||
		slices.ContainsFunc(candidates, func(member definitionfixture.Member) bool { return member.ID == admin.MemberID }) {
		t.Fatalf("incorrect candidate list: %+v", candidates)
	}
	_, err = db.ExecContext(ctx, `INSERT INTO tenants (id, name, slug) VALUES ('other-team', '其他组织', 'other-team')`)
	must(t, err)
	_, err = db.ExecContext(ctx, `WITH account AS (
			INSERT INTO users (id,name) VALUES ('019c0000-0000-7000-8000-000000000102','Outside editor') RETURNING id
		)
		INSERT INTO tenant_members (tenant_id, id, user_id) SELECT 'other-team', 'outside-editor', id FROM account`)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, "outside-editor", "editor")
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, admin.MemberID, "viewer")
	requireStatus(t, err, http.StatusConflict)
	requireStatus(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, admin.MemberID), http.StatusConflict)

	member, err := repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	if member.Role != "editor" || member.Name == "" {
		t.Fatalf("incorrect added member: %+v", member)
	}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	roster, err := repo.Definition.ProjectMembers(ctx, definitionActorForTest(editor), project.ID)
	must(t, err)
	if len(roster) != 2 || roster[0].Disabled || roster[1].Disabled {
		t.Fatalf("incorrect roster: %+v", roster)
	}
	setDisabled := func(disabled bool) {
		t.Helper()
		_, err := db.ExecContext(ctx, `UPDATE tenant_members SET disabled_at=CASE WHEN $3 THEN statement_timestamp() END WHERE (tenant_id,id)=($1,$2)`,
			admin.TenantID, editor.MemberID, disabled)
		must(t, err)
	}
	setDisabled(true)
	roster, err = repo.Definition.ProjectMembers(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	for _, listed := range roster {
		if listed.Disabled != (listed.ID == editor.MemberID) {
			t.Fatalf("the roster does not tell who is disabled: %+v", roster)
		}
	}
	setDisabled(false)
	_, err = repo.Definition.MemberCandidates(ctx, definitionActorForTest(editor), project.ID)
	requireStatus(t, err, http.StatusForbidden)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(editor), project.ID, "chen", "viewer")
	requireStatus(t, err, http.StatusForbidden)

	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(editor), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "requirement", Title: "后台权限修订", AssigneeIDs: []string{editor.MemberID},
	}, "")
	must(t, err)
	requireStatus(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID), http.StatusConflict)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "viewer")
	must(t, err)
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(editor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "只读不能新增"}, "")
	requireStatus(t, err, http.StatusForbidden)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, item.ID, workitemtx.UpdateRecordTxInput{
		Revision: item.Revision, AssigneeIDs: []string{},
	})
	must(t, err)
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID))
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID))
	_, err = repo.Definition.ProjectMembers(ctx, definitionActorForTest(editor), project.ID)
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

	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "admin")
	must(t, err)
	results := make(chan error, 2)
	for _, actor := range []testworld.Actor{admin, editor} {
		go func() {
			results <- repo.Definition.RemoveProjectMember(ctx, definitionActorForTest(actor), project.ID, actor.MemberID)
		}()
	}
	succeeded := 0
	for range 2 {
		err := <-results
		if err == nil {
			succeeded++
			continue
		}
		var domain *errs.Error
		if !errors.As(err, &domain) || domain.Code != "last_project_admin" {
			t.Fatalf("unexpected concurrent member removal result: %v", err)
		}
	}
	if succeeded != 1 {
		t.Fatalf("expected one administrator to remain, got %d successful removals", succeeded)
	}
}

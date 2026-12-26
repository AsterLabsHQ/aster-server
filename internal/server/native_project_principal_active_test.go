package server_test

import (
	"net/http"
	"slices"
	"testing"

	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/panoramafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemqueryfixture"
)

func TestSuspendedAccountProjectSourceAdmissionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, repo.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	human, err := repo.Identity.CreateTenantMember(ctx, identityTestSubject(t, owner), owner.RequestID, identityfixture.CreateTenantMemberInput{
		Kind: identityfixture.MemberKindHuman, Name: "Project admission member", Login: "project.admission",
	})
	must(t, err)
	setup, err := repo.Identity.IssuePasswordSetup(ctx, identityTestSubject(t, owner), human.ID)
	must(t, err)
	session, err := repo.Identity.CompleteMemberPasswordSetup(ctx, owner.TenantID, setup.Token, "correct horse battery")
	must(t, err)
	resolved, err := repo.Identity.ResolveMemberSession(ctx, owner.TenantID, session.Token)
	must(t, err)
	member := testworld.Actor{TenantID: resolved.TenantID, MemberID: resolved.MemberID}
	if member.MemberID != human.ID {
		t.Fatalf("resolved member %q, expected %q", member.MemberID, human.ID)
	}
	agent, err := repo.Identity.CreateTenantMember(ctx, identityTestSubject(t, owner), owner.RequestID, identityfixture.CreateTenantMemberInput{
		Kind: identityfixture.MemberKindAgent, Name: "Project admission agent",
	})
	must(t, err)
	agentActor := testworld.Actor{TenantID: agent.TenantID, MemberID: agent.ID}

	first := viewFixtureLinkProject(t, repo, owner, "Project admission first")
	second := viewFixtureLinkProject(t, repo, owner, "Project admission second")
	request := workitemqueryfixture.CrossProjectRecordQueryInput{}
	for _, project := range []definitionmodel.Project{first, second} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, member.MemberID, "editor")
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, agent.ID, "viewer")
		must(t, err)
		request.Projects = append(request.Projects, workitemqueryfixture.CrossRecordProjectQuery{
			ProjectID: project.ID, Query: workitemqueryfixture.RecordQueryInput{TypeIDs: []string{"bug"}},
		})
	}
	target, err := createAPITestRecord(t, repo.WorkItems, ctx, owner, first.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "Assigned toward the first project", AssigneeIDs: []string{member.MemberID},
	}, "")
	must(t, err)
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, owner, second.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "Visible in the second project",
	}, "")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), first.SpaceID, member.MemberID, "member")
	must(t, err)
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, owner), viewsmodel.PanoramaViewInput{
		Name: "Project admission panorama", SpaceID: first.SpaceID, Visibility: "shared",
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: first.ID, TypeID: "bug"}, {ProjectID: second.ID, TypeID: "bug"}},
	})
	must(t, err)

	assertReadableProject := func(actor testworld.Actor) {
		t.Helper()
		detail, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, actor), first.ID, target.ID)
		must(t, err)
		if detail.ID != target.ID {
			t.Fatalf("incorrect record detail: %q", detail.ID)
		}
		projects, err := repo.Definition.Projects(ctx, definitionActorForAPITest(t, actor))
		must(t, err)
		for _, id := range []string{first.ID, second.ID} {
			if !slices.ContainsFunc(projects, func(p definitionmodel.Project) bool { return p.ID == id }) {
				t.Fatalf("project %q missing from admitted list: %+v", id, projects)
			}
		}
		page, err := repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, actor), request)
		must(t, err)
		if len(page.Items) != 2 || len(page.ProjectRevisions) != 2 {
			t.Fatalf("expected records and revisions from both projects: %+v", page)
		}
	}
	assertReadableProject(member)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), second.ID, member.MemberID, "admin")
	must(t, err)
	_, err = repo.Definition.Config(ctx, definitionActorForAPITest(t, member), second.ID)
	must(t, err)
	_, err = repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, member), second.ID)
	must(t, err)
	history, err := repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, member), first.ID, target.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(history.Items) == 0 {
		t.Fatal("active project member cannot read record history")
	}
	work, err := repo.WorkItemProjects.MyWork(ctx, workItemActorForAPITest(t, member), workitemmodel.MyWorkQuery{})
	must(t, err)
	if len(work.Items) != 1 || work.Items[0].Record.ID != target.ID {
		t.Fatalf("active member cannot read assigned work: %+v", work)
	}
	panorama, err := repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, member), view.ID, panoramafixture.ViewQueryInput{})
	must(t, err)
	if len(panorama.Items) != 2 {
		t.Fatalf("active member cannot read both panorama sources: %+v", panorama)
	}

	updated, err := db.ExecContext(ctx, `UPDATE users SET status = 'suspended', suspended_at = clock_timestamp()
		WHERE id = (SELECT user_id FROM tenant_members WHERE (tenant_id,id) = ($1,$2))`, member.TenantID, member.MemberID)
	must(t, err)
	changed, err := updated.RowsAffected()
	must(t, err)
	if changed != 1 {
		t.Fatalf("suspended %d user accounts, expected one", changed)
	}
	var membershipActive bool
	must(t, db.QueryRowContext(ctx, `SELECT disabled_at IS NULL FROM tenant_members WHERE (tenant_id,id) = ($1,$2)`,
		member.TenantID, member.MemberID).Scan(&membershipActive))
	if !membershipActive {
		t.Fatal("fixture must suspend the global account while leaving the tenant membership active")
	}
	_, err = repo.Identity.ResolveMemberSession(ctx, owner.TenantID, session.Token)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_member_session")

	// Reuse the resolved principal without going through HTTP credential middleware.
	_, err = repo.Definition.Config(ctx, definitionActorForAPITest(t, member), second.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, member), second.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, member), first.ID, target.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, member), first.ID, workitemqueryfixture.RecordQueryInput{})
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, member), first.ID, target.ID, workitemmodel.RecordPageQuery{})
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, member, first.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "Denied write"}, "")
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, member), request)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	projects, err := repo.Definition.Projects(ctx, definitionActorForAPITest(t, member))
	must(t, err)
	if len(projects) != 0 {
		t.Fatalf("suspended account can still enumerate projects: %+v", projects)
	}
	work, err = repo.WorkItemProjects.MyWork(ctx, workItemActorForAPITest(t, member), workitemmodel.MyWorkQuery{})
	must(t, err)
	if len(work.Items) != 0 {
		t.Fatalf("suspended account can still enumerate assigned work: %+v", work)
	}
	panorama, err = repo.Panorama.QueryPanoramaView(ctx, viewFixtureSubject(t, member), view.ID, panoramafixture.ViewQueryInput{})
	if err != nil {
		requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	} else if len(panorama.Items) != 0 {
		t.Fatalf("suspended account can still read panorama project sources: %+v", panorama)
	}

	assertReadableProject(owner)
	assertReadableProject(agentActor)
}

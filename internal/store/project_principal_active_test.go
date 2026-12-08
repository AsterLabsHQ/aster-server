package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/identityfixture"
	"ones.local/backend/internal/testworld/panoramafixture"
	"ones.local/backend/internal/testworld/workitemqueryfixture"
)

func TestSuspendedAccountProjectSourceAdmissionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	human, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(owner), owner.RequestID, identityfixture.CreateTenantMemberInput{
		Kind: identityfixture.MemberKindHuman, Name: "Project admission member", Login: "project.admission",
	})
	must(t, err)
	setup, err := identityServiceForTest(repo).IssuePasswordSetup(ctx, identitySubjectForTest(owner), human.ID)
	must(t, err)
	session, err := identityServiceForTest(repo).CompletePasswordSetup(ctx, setup.Token, "correct horse battery")
	must(t, err)
	resolved, err := identityServiceForTest(repo).ResolveMemberSession(ctx, session.Token)
	must(t, err)
	member := store.Principal{TenantID: resolved.TenantID, MemberID: resolved.MemberID}
	if member.MemberID != human.ID {
		t.Fatalf("resolved member %q, expected %q", member.MemberID, human.ID)
	}
	agent, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(owner), owner.RequestID, identityfixture.CreateTenantMemberInput{
		Kind: identityfixture.MemberKindAgent, Name: "Project admission agent",
	})
	must(t, err)
	agentActor := store.Principal{TenantID: agent.TenantID, MemberID: agent.ID}

	first := createLinkTestProject(t, repo, owner, "Project admission first")
	second := createLinkTestProject(t, repo, owner, "Project admission second")
	request := workitemqueryfixture.CrossProjectRecordQueryInput{}
	for _, project := range []store.Project{first, second} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, member.MemberID, "editor")
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, agent.ID, "viewer")
		must(t, err)
		request.Projects = append(request.Projects, workitemqueryfixture.CrossRecordProjectQuery{
			ProjectID: project.ID, Query: workitemqueryfixture.RecordQueryInput{TypeIDs: []string{"bug"}},
		})
	}
	target, err := createRecordForTest(repo, ctx, owner, first.ID, store.CreateRecordInput{
		TypeID: "bug", Title: "Assigned toward the first project", AssigneeIDs: []string{member.MemberID},
	}, "")
	must(t, err)
	_, err = createRecordForTest(repo, ctx, owner, second.ID, store.CreateRecordInput{
		TypeID: "bug", Title: "Visible in the second project",
	}, "")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), first.SpaceID, member.MemberID, "member")
	must(t, err)
	view, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(owner), store.PanoramaViewInput{
		Name: "Project admission panorama", SpaceID: first.SpaceID, Visibility: "shared",
		Sources: []store.PanoramaViewSource{{ProjectID: first.ID, TypeID: "bug"}, {ProjectID: second.ID, TypeID: "bug"}},
	})
	must(t, err)

	assertReadableProject := func(actor store.Principal) {
		t.Helper()
		detail, err := readWorkItemRecord(repo, ctx, actor, first.ID, target.ID)
		must(t, err)
		if detail.ID != target.ID {
			t.Fatalf("incorrect record detail: %q", detail.ID)
		}
		projects, err := definitionServiceForTest(repo).Projects(ctx, definitionActorForTest(actor))
		must(t, err)
		for _, id := range []string{first.ID, second.ID} {
			if !slices.ContainsFunc(projects, func(p store.Project) bool { return p.ID == id }) {
				t.Fatalf("project %q missing from admitted list: %+v", id, projects)
			}
		}
		page, err := queryRecordsAcrossProjects(repo, ctx, actor, request)
		must(t, err)
		if len(page.Items) != 2 || len(page.ProjectRevisions) != 2 {
			t.Fatalf("expected records and revisions from both projects: %+v", page)
		}
	}
	assertReadableProject(member)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), second.ID, member.MemberID, "admin")
	must(t, err)
	_, err = definitionServiceForTest(repo).Config(ctx, definitionActorForTest(member), second.ID)
	must(t, err)
	_, err = definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(member), second.ID)
	must(t, err)
	history, err := readWorkItemRecordHistory(repo, ctx, member, first.ID, target.ID, store.RecordPageQuery{})
	must(t, err)
	if len(history.Items) == 0 {
		t.Fatal("active project member cannot read record history")
	}
	work, err := readWorkItemMyWork(repo, ctx, member, store.MyWorkQuery{})
	must(t, err)
	if len(work.Items) != 1 || work.Items[0].Record.ID != target.ID {
		t.Fatalf("active member cannot read assigned work: %+v", work)
	}
	panorama, err := queryPanoramaView(repo, ctx, member, view.ID, panoramafixture.ViewQueryInput{})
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
	_, err = identityServiceForTest(repo).ResolveMemberSession(ctx, session.Token)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_member_session")

	// Reuse the resolved principal without going through HTTP credential middleware.
	_, err = definitionServiceForTest(repo).Config(ctx, definitionActorForTest(member), second.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(member), second.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = readWorkItemRecord(repo, ctx, member, first.ID, target.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = queryRecords(repo, ctx, member, first.ID, store.RecordQueryInput{})
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = readWorkItemRecordHistory(repo, ctx, member, first.ID, target.ID, store.RecordPageQuery{})
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = createRecordForTest(repo, ctx, member, first.ID, store.CreateRecordInput{TypeID: "bug", Title: "Denied write"}, "")
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = queryRecordsAcrossProjects(repo, ctx, member, request)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	projects, err := definitionServiceForTest(repo).Projects(ctx, definitionActorForTest(member))
	must(t, err)
	if len(projects) != 0 {
		t.Fatalf("suspended account can still enumerate projects: %+v", projects)
	}
	work, err = readWorkItemMyWork(repo, ctx, member, store.MyWorkQuery{})
	must(t, err)
	if len(work.Items) != 0 {
		t.Fatalf("suspended account can still enumerate assigned work: %+v", work)
	}
	panorama, err = queryPanoramaView(repo, ctx, member, view.ID, panoramafixture.ViewQueryInput{})
	if err != nil {
		requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	} else if len(panorama.Items) != 0 {
		t.Fatalf("suspended account can still read panorama project sources: %+v", panorama)
	}

	assertReadableProject(owner)
	assertReadableProject(agentActor)
}

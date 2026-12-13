package definition_test

import (
	"net/http"
	"slices"
	"testing"

	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/panoramafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestSuspendedAccountSpaceAdmissionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, repo.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	human, err := repo.Identity.CreateTenantMember(ctx, testSubject(owner), owner.RequestID, identityfixture.CreateTenantMemberInput{
		Kind: identityfixture.MemberKindHuman, Name: "Space admission member", Login: "space.admission",
	})
	must(t, err)
	setup, err := repo.Identity.IssuePasswordSetup(ctx, testSubject(owner), human.ID)
	must(t, err)
	session, err := repo.Identity.CompleteMemberPasswordSetup(ctx, owner.TenantID, setup.Token, "correct horse battery")
	must(t, err)
	resolved, err := repo.Identity.ResolveMemberSession(ctx, owner.TenantID, session.Token)
	must(t, err)
	member := testworld.Actor{TenantID: resolved.TenantID, MemberID: resolved.MemberID}
	if member.MemberID != human.ID {
		t.Fatalf("resolved member %q, expected %q", member.MemberID, human.ID)
	}
	must(t, repo.BootstrapTenantAdmin(ctx, owner.TenantID, member.MemberID))
	agent, err := repo.Identity.CreateTenantMember(ctx, testSubject(owner), owner.RequestID, identityfixture.CreateTenantMemberInput{
		Kind: identityfixture.MemberKindAgent, Name: "Space admission agent",
	})
	must(t, err)
	agentActor := testworld.Actor{TenantID: agent.TenantID, MemberID: agent.ID}

	project := createLinkTestProject(t, repo, owner, "Direct space admission")
	inheritedSpace, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "Inherited space admission")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), project.SpaceID, member.MemberID, "admin")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), project.SpaceID, agent.ID, "member")
	must(t, err)
	directory, err := repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{
		Departments: []identityfixture.OrganizationDepartmentInput{
			{Key: "leads", Name: "Leads", Active: true, MemberIDs: []string{}},
			{Key: "leads-child", ParentKey: "leads", Name: "Team leads", Active: true, MemberIDs: []string{member.MemberID}},
		},
	})
	must(t, err)
	lead := slices.IndexFunc(directory.Departments, func(department identityfixture.OrganizationDepartment) bool { return department.Key == "leads" })
	if lead == -1 {
		t.Fatal("missing parent department")
	}
	_, err = repo.Definition.ReplaceSpaceDepartmentGrants(ctx, definitionActorForTest(owner), inheritedSpace.ID, definitionfixture.SpaceDepartmentGrantsInput{
		AdminDepartmentIDs: []string{directory.Departments[lead].ID}, MemberDepartmentIDs: []string{},
	})
	must(t, err)
	view, err := repo.Views.CreatePanoramaView(ctx, viewActor(owner), viewsmodel.PanoramaViewInput{
		Name: "Space admission panorama", SpaceID: project.SpaceID, Visibility: "shared",
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: "bug"}},
	})
	must(t, err)
	currentPolicy, err := repo.Definition.SpaceAccessPolicy(ctx, definitionActorForTest(member), inheritedSpace.ID)
	must(t, err)
	assertRole := func(actor testworld.Actor, spaceID, role string) {
		t.Helper()
		spaces, err := repo.Definition.Spaces(ctx, definitionActorForTest(actor))
		must(t, err)
		if !slices.ContainsFunc(spaces, func(space definitionmodel.Space) bool { return space.ID == spaceID && space.Role == role }) {
			t.Fatalf("expected %s for space %q: %+v", role, spaceID, spaces)
		}
	}
	assertRole(member, project.SpaceID, "admin")
	assertRole(member, inheritedSpace.ID, "admin")
	visible, err := repo.Views.PanoramaView(ctx, viewActor(member), view.ID)
	must(t, err)
	if visible.ID != view.ID || !visible.CanEdit {
		t.Fatalf("active space administrator cannot read panorama metadata: %+v", visible)
	}

	updated, err := db.ExecContext(ctx, `UPDATE users SET status = 'suspended', suspended_at = clock_timestamp()
		WHERE id = (SELECT user_id FROM tenant_members WHERE (tenant_id,id) = ($1,$2))`, member.TenantID, member.MemberID)
	must(t, err)
	changed, err := updated.RowsAffected()
	must(t, err)
	if changed != 1 {
		t.Fatalf("suspended %d user accounts, expected one", changed)
	}
	_, err = repo.Identity.ResolveMemberSession(ctx, owner.TenantID, session.Token)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_member_session")

	// Internal callers can hold a previously resolved principal after its session is revoked.
	spaces, err := repo.Definition.Spaces(ctx, definitionActorForTest(member))
	must(t, err)
	if len(spaces) != 0 {
		t.Fatalf("suspended account still sees spaces: %+v", spaces)
	}
	for _, spaceID := range []string{project.SpaceID, inheritedSpace.ID} {
		_, err := repo.Definition.SpaceSettings(ctx, definitionActorForTest(member), spaceID)
		requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	}
	_, err = repo.Views.PanoramaView(ctx, viewActor(member), view.ID)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = repo.Panorama.QuerySpaceWorkloadTimeline(ctx, testSubject(member), project.SpaceID, panoramafixture.WorkloadTimelineInput{
		Scope: "team", MemberIDs: []string{owner.MemberID},
		DateRange: panoramafixture.MetricDateRange{StartDate: "2026-02-10", EndDate: "2026-02-10"},
	})
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	_, err = repo.Definition.ReplaceSpaceAccessPolicy(ctx, definitionActorForTest(member), inheritedSpace.ID, definitionfixture.ReplaceSpaceAccessPolicyInput{
		ExpectedRevision: currentPolicy.Revision, ApproverMemberIDs: []string{owner.MemberID},
	})
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	onDisk, err := repo.Definition.SpaceAccessPolicy(ctx, definitionActorForTest(owner), inheritedSpace.ID)
	must(t, err)
	if onDisk.Revision != currentPolicy.Revision || !slices.Equal(onDisk.ApproverMemberIDs, currentPolicy.ApproverMemberIDs) {
		t.Fatalf("denied policy change modified storage: %+v", onDisk)
	}

	adminGroups, err := repo.Definition.SpaceUserGroups(ctx, definitionActorForTest(owner), project.SpaceID)
	must(t, err)
	for _, group := range adminGroups.SystemGroups {
		if slices.Contains(group.MemberIDs, member.MemberID) {
			t.Fatalf("suspended account remains in effective group %s: %+v", group.ID, group)
		}
	}
	roster, err := repo.Definition.SpaceMembers(ctx, definitionActorForTest(owner), project.SpaceID)
	must(t, err)
	if !slices.ContainsFunc(roster, func(item definitionfixture.SpaceMember) bool {
		return item.ID == member.MemberID && item.Role == "admin"
	}) {
		t.Fatal("retained direct membership is unavailable for management")
	}
	requireDomainError(t, repo.Definition.RemoveSpaceMember(ctx, definitionActorForTest(owner), project.SpaceID, owner.MemberID), http.StatusConflict, "last_space_admin")
	assertRole(owner, project.SpaceID, "admin")
	assertRole(agentActor, project.SpaceID, "member")
	_, err = repo.Definition.SpaceSettings(ctx, definitionActorForTest(agentActor), project.SpaceID)
	must(t, err)
	_, err = repo.Definition.Spaces(ctx, definitionActorForTest(installConfigurationTestApp(t, repo, owner, "空间准入应用")))
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
}

package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/identityfixture"
	"ones.local/backend/internal/testworld/panoramafixture"
)

func TestSuspendedAccountSpaceAdmissionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newIdentityStoreForTest(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	human, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(owner), owner.RequestID, identityfixture.CreateTenantMemberInput{
		Kind: identityfixture.MemberKindHuman, Name: "Space admission member", Login: "space.admission",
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
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, member.MemberID))
	agent, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(owner), owner.RequestID, identityfixture.CreateTenantMemberInput{
		Kind: identityfixture.MemberKindAgent, Name: "Space admission agent",
	})
	must(t, err)
	agentActor := store.Principal{TenantID: agent.TenantID, MemberID: agent.ID}

	project := createLinkTestProject(t, repo, owner, "Direct space admission")
	inheritedSpace, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "Inherited space admission")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), project.SpaceID, member.MemberID, "admin")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), project.SpaceID, agent.ID, "member")
	must(t, err)
	directory, err := identityServiceForTest(repo).ReplaceOrganizationDirectory(ctx, identitySubjectForTest(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{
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
	_, err = definitionServiceForTest(repo).ReplaceSpaceDepartmentGrants(ctx, definitionActorForTest(owner), inheritedSpace.ID, definitionfixture.SpaceDepartmentGrantsInput{
		AdminDepartmentIDs: []string{directory.Departments[lead].ID}, MemberDepartmentIDs: []string{},
	})
	must(t, err)
	view, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(owner), store.PanoramaViewInput{
		Name: "Space admission panorama", SpaceID: project.SpaceID, Visibility: "shared",
		Sources: []store.PanoramaViewSource{{ProjectID: project.ID, TypeID: "bug"}},
	})
	must(t, err)
	currentPolicy, err := definitionServiceForTest(repo).SpaceAccessPolicy(ctx, definitionActorForTest(member), inheritedSpace.ID)
	must(t, err)
	assertRole := func(actor store.Principal, spaceID, role string) {
		t.Helper()
		spaces, err := definitionServiceForTest(repo).Spaces(ctx, definitionActorForTest(actor))
		must(t, err)
		if !slices.ContainsFunc(spaces, func(space store.Space) bool { return space.ID == spaceID && space.Role == role }) {
			t.Fatalf("expected %s for space %q: %+v", role, spaceID, spaces)
		}
	}
	assertRole(member, project.SpaceID, "admin")
	assertRole(member, inheritedSpace.ID, "admin")
	visible, err := viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(member), view.ID)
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
	_, err = identityServiceForTest(repo).ResolveMemberSession(ctx, session.Token)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_member_session")

	// Internal callers can hold a previously resolved principal after its session is revoked.
	spaces, err := definitionServiceForTest(repo).Spaces(ctx, definitionActorForTest(member))
	must(t, err)
	if len(spaces) != 0 {
		t.Fatalf("suspended account still sees spaces: %+v", spaces)
	}
	for _, spaceID := range []string{project.SpaceID, inheritedSpace.ID} {
		_, err := definitionServiceForTest(repo).SpaceSettings(ctx, definitionActorForTest(member), spaceID)
		requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	}
	_, err = viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(member), view.ID)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = querySpaceWorkloadTimeline(repo, ctx, member, project.SpaceID, panoramafixture.WorkloadTimelineInput{
		Scope: "team", MemberIDs: []string{owner.MemberID},
		DateRange: panoramafixture.MetricDateRange{StartDate: "2026-02-10", EndDate: "2026-02-10"},
	})
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	_, err = definitionServiceForTest(repo).ReplaceSpaceAccessPolicy(ctx, definitionActorForTest(member), inheritedSpace.ID, definitionfixture.ReplaceSpaceAccessPolicyInput{
		ExpectedRevision: currentPolicy.Revision, ApproverMemberIDs: []string{owner.MemberID},
	})
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	onDisk, err := definitionServiceForTest(repo).SpaceAccessPolicy(ctx, definitionActorForTest(owner), inheritedSpace.ID)
	must(t, err)
	if onDisk.Revision != currentPolicy.Revision || !slices.Equal(onDisk.ApproverMemberIDs, currentPolicy.ApproverMemberIDs) {
		t.Fatalf("denied policy change modified storage: %+v", onDisk)
	}

	adminGroups, err := definitionServiceForTest(repo).SpaceUserGroups(ctx, definitionActorForTest(owner), project.SpaceID)
	must(t, err)
	for _, group := range adminGroups.SystemGroups {
		if slices.Contains(group.MemberIDs, member.MemberID) {
			t.Fatalf("suspended account remains in effective group %s: %+v", group.ID, group)
		}
	}
	roster, err := definitionServiceForTest(repo).SpaceMembers(ctx, definitionActorForTest(owner), project.SpaceID)
	must(t, err)
	if !slices.ContainsFunc(roster, func(item definitionfixture.SpaceMember) bool {
		return item.ID == member.MemberID && item.Role == "admin"
	}) {
		t.Fatal("retained direct membership is unavailable for management")
	}
	requireDomainError(t, definitionServiceForTest(repo).RemoveSpaceMember(ctx, definitionActorForTest(owner), project.SpaceID, owner.MemberID), http.StatusConflict, "last_space_admin")
	assertRole(owner, project.SpaceID, "admin")
	assertRole(agentActor, project.SpaceID, "member")
	_, err = definitionServiceForTest(repo).SpaceSettings(ctx, definitionActorForTest(agentActor), project.SpaceID)
	must(t, err)
	_, err = definitionServiceForTest(repo).Spaces(ctx, definitionActorForTest(store.Principal{TenantID: owner.TenantID, AppID: "space-admission-app"}))
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
}

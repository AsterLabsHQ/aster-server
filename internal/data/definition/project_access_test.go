package definition_test

import (
	"net/http"
	"testing"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	definitionquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectAccessDepartmentScopeOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	repo := world.Definition
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "project-departments"}
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	owner := definitionActorForTest(admin)
	reviewer := definitionActorForTest(testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"})
	member := definitionActorForTest(testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"})
	directory, err := world.Identity.ReplaceOrganizationDirectory(ctx, owner.Subject, owner.RequestID, identityfixture.OrganizationDirectoryInput{
		Departments: []identityfixture.OrganizationDepartmentInput{
			{Key: "management", Name: "管理组", Active: true, MemberIDs: []string{}},
			{Key: "leads", Name: "负责人", ParentKey: "management", Active: true, MemberIDs: []string{reviewer.MemberID()}},
			{Key: "team", Name: "协作组", Active: true, MemberIDs: []string{member.MemberID()}},
		},
	})
	must(t, err)
	ids := make(map[string]string)
	for _, department := range directory.Departments {
		ids[department.Key] = department.ID
	}
	space, err := repo.CreateSpace(ctx, owner, "部门授权空间")
	must(t, err)
	input := definitionbiz.SpaceDepartmentGrantsInput{
		AdminDepartmentIDs: []string{ids["management"]}, MemberDepartmentIDs: []string{ids["team"]},
	}
	grants, err := repo.ReplaceSpaceDepartmentGrants(ctx, owner, space.ID, input)
	must(t, err)
	project, err := repo.CreateProject(ctx, owner, definitionbiz.CreateProjectInput{SpaceID: space.ID, Name: "跨组协作"})
	must(t, err)
	enabled := true
	_, err = repo.UpdateProjectSettings(ctx, reviewer, project.ID, definitionbiz.UpdateProjectSettingsInput{
		ExpectedName: project.Name, Name: project.Name, AccessRequestsEnabled: &enabled,
	})
	must(t, err)
	apply := definitionbiz.SubmitProjectAccessRequestInput{RequestedRole: "viewer"}
	own, err := repo.SubmitProjectAccessRequest(ctx, reviewer, project.ID, "join", apply)
	must(t, err)
	review := definitionquery.ProjectAccessRequestQuery{View: "review"}
	page, err := repo.ProjectAccessRequests(ctx, reviewer, project.ID, review)
	must(t, err)
	if len(page.Items) != 0 {
		t.Fatalf("own request in review queue: %+v", page)
	}
	approve := definitionbiz.DecideProjectAccessRequestInput{Decision: "approve", ExpectedRevision: 1}
	_, err = repo.DecideProjectAccessRequest(ctx, reviewer, project.ID, own.ID, approve)
	requireDomainError(t, err, http.StatusForbidden, "project_access_request_self_review")
	_, err = repo.WithdrawProjectAccessRequest(ctx, reviewer, project.ID, own.ID, definitionbiz.WithdrawProjectAccessRequestInput{ExpectedRevision: 1})
	must(t, err)
	request, err := repo.SubmitProjectAccessRequest(ctx, member, project.ID, "join", apply)
	must(t, err)
	page, err = repo.ProjectAccessRequests(ctx, reviewer, project.ID, review)
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != request.ID {
		t.Fatalf("department review scope: %+v", page)
	}
	input.AdminDepartmentIDs, input.Revision = []string{}, grants.Revision
	_, err = repo.ReplaceSpaceDepartmentGrants(ctx, owner, space.ID, input)
	must(t, err)
	_, err = repo.ProjectAccessRequests(ctx, reviewer, project.ID, review)
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.DecideProjectAccessRequest(ctx, reviewer, project.ID, request.ID, approve)
	requireStatus(t, err, http.StatusNotFound)
	// A direct project administrator needs no space role to review.
	_, err = repo.SetProjectMember(ctx, owner, project.ID, reviewer.MemberID(), "admin")
	must(t, err)
	_, err = repo.DecideProjectAccessRequest(ctx, reviewer, project.ID, request.ID, approve)
	must(t, err)
}

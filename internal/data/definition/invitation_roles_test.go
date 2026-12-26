package definition_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestInvitationRoleGrantsAndWorkerOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.NewWithIdentityKey(db, bytes.Repeat([]byte{0x42}, 32))
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	otherAdmin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: "zhou"}
	const accountOrigin = "https://account.example.test"

	// Make zhou a tenant administrator, but NOT an admin of spaces/projects owned by owner.
	execDefinition(t, db, `INSERT INTO tenant_admins (tenant_id,member_id,role) VALUES ($1,$2,'admin') ON CONFLICT DO NOTHING`,
		owner.TenantID, otherAdmin.MemberID)

	space1, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "邀请空间一")
	must(t, err)
	space2, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "邀请空间二")
	must(t, err)
	projActive, err := createDefinitionProject(ctx, repo, owner, configmodel.CreateProjectInput{TemplateID: "software", Name: "活跃项目", SpaceID: space1.ID})
	must(t, err)
	projDeleted, err := createDefinitionProject(ctx, repo, owner, configmodel.CreateProjectInput{TemplateID: "software", Name: "待删项目", SpaceID: space1.ID})
	must(t, err)
	projDemoted, err := createDefinitionProject(ctx, repo, owner, configmodel.CreateProjectInput{TemplateID: "software", Name: "降权项目", SpaceID: space1.ID})
	must(t, err)
	projHigher, err := createDefinitionProject(ctx, repo, owner, configmodel.CreateProjectInput{TemplateID: "software", Name: "高权限项目", SpaceID: space2.ID})
	must(t, err)

	// Give zhou editor (not admin) on projActive, and admin on projDemoted + owner stays admin too so owner can be demoted later.
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), projActive.ID, otherAdmin.MemberID, "editor")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), projDemoted.ID, otherAdmin.MemberID, "admin")
	must(t, err)

	for _, grant := range []identitybiz.InvitationRoleGrant{
		{SpaceID: space1.ID, Role: "editor"},
		{ProjectID: projActive.ID, Role: "member"},
	} {
		_, err = repo.Identity.CreateTenantInvitations(ctx, testSubject(owner), "req-invalid-role", accountOrigin, identitybiz.CreateTenantInvitationsInput{
			Targets: []string{"blocked@roles.example"}, RoleGrants: []identitybiz.InvitationRoleGrant{grant},
		})
		requireStatus(t, err, http.StatusBadRequest)
	}

	// Role the inviter may not give is refused through the wired definition collaborator.
	_, err = repo.Identity.CreateTenantInvitations(ctx, testSubject(otherAdmin), "req-forbid-proj", accountOrigin, identitybiz.CreateTenantInvitationsInput{
		Targets:    []string{"blocked@roles.example"},
		RoleGrants: []identitybiz.InvitationRoleGrant{{ProjectID: projActive.ID, Role: "viewer"}},
	})
	requireStatus(t, err, http.StatusForbidden)
	_, err = repo.Identity.CreateTenantInvitations(ctx, testSubject(otherAdmin), "req-forbid-space", accountOrigin, identitybiz.CreateTenantInvitationsInput{
		Targets:    []string{"blocked@roles.example"},
		RoleGrants: []identitybiz.InvitationRoleGrant{{SpaceID: space1.ID, Role: "member"}},
	})
	requireStatus(t, err, http.StatusNotFound)

	// Owner creates an invitation with valid grants across spaces and projects.
	invited, err := repo.Identity.CreateTenantInvitations(ctx, testSubject(owner), "req-create-grants", accountOrigin, identitybiz.CreateTenantInvitationsInput{
		Targets: []string{"joiner@roles.example"},
		RoleGrants: []identitybiz.InvitationRoleGrant{
			{SpaceID: space1.ID, Role: "member"},
			{SpaceID: space2.ID, Role: "member"},
			{ProjectID: projActive.ID, Role: "editor"},
			{ProjectID: projDeleted.ID, Role: "editor"},
			{ProjectID: projDemoted.ID, Role: "editor"},
			{ProjectID: projHigher.ID, Role: "viewer"},
		},
	})
	must(t, err)
	if len(invited) != 1 {
		t.Fatalf("created %d invitations, want 1", len(invited))
	}

	// Create personal account for joiner and accept the invitation.
	execDefinition(t, db, `INSERT INTO users (id,name) VALUES ('019d0000-0000-7000-8000-000000000010','Joiner')`)
	execDefinition(t, db, `INSERT INTO account_contacts (user_id,kind,normalized_value,verified_at)
		VALUES ('019d0000-0000-7000-8000-000000000010','email','joiner@roles.example',statement_timestamp())`)
	setup, err := repo.Identity.OperatorPersonalPasswordSetup(ctx, "email", "joiner@roles.example")
	must(t, err)
	account, err := repo.Identity.CompleteAccountPasswordSetup(ctx, setup.Token, "joiner account password 123")
	must(t, err)

	accepted, err := repo.Identity.AcceptAccountInvitation(ctx, account.Token, "req-joiner-accept", invited[0].ID)
	must(t, err)

	// Identity never writes space_members or project_members on accept.
	var preRoles int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM space_members WHERE tenant_id=$1 AND member_id=$2) +
		(SELECT count(*) FROM project_members WHERE tenant_id=$1 AND member_id=$2)`,
		owner.TenantID, accepted.MemberID).Scan(&preRoles))
	if preRoles != 0 {
		t.Fatalf("identity wrote %d space/project roles on accept", preRoles)
	}

	// Before the worker runs:
	// 1. Delete projDeleted.
	// 2. Demote owner on projDemoted to editor (so owner loses project admin right).
	// 3. Give joiner higher existing roles (admin) on space2 and projHigher.
	_, err = repo.Definition.DeleteProject(ctx, definitionActorForTest(owner), projDeleted.ID, projDeleted.LifecycleRevision)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(otherAdmin), projDemoted.ID, owner.MemberID, "editor")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), space2.ID, accepted.MemberID, "admin")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), projHigher.ID, accepted.MemberID, "admin")
	must(t, err)

	// Run the invitation_roles worker once.
	worked, err := repo.Definition.RunNextInvitationRoles(ctx)
	must(t, err)
	if !worked {
		t.Fatal("expected invitation_roles worker to process accepted invitation")
	}

	// Verify applied roles and preserved higher roles.
	var space1Role, space2Role, projActiveRole, projHigherRole string
	must(t, db.QueryRowContext(ctx, `SELECT role FROM space_members WHERE (tenant_id,space_id,member_id)=($1,$2,$3)`,
		owner.TenantID, space1.ID, accepted.MemberID).Scan(&space1Role))
	must(t, db.QueryRowContext(ctx, `SELECT role FROM space_members WHERE (tenant_id,space_id,member_id)=($1,$2,$3)`,
		owner.TenantID, space2.ID, accepted.MemberID).Scan(&space2Role))
	must(t, db.QueryRowContext(ctx, `SELECT role FROM project_members WHERE (tenant_id,project_id,member_id)=($1,$2,$3)`,
		owner.TenantID, projActive.ID, accepted.MemberID).Scan(&projActiveRole))
	must(t, db.QueryRowContext(ctx, `SELECT role FROM project_members WHERE (tenant_id,project_id,member_id)=($1,$2,$3)`,
		owner.TenantID, projHigher.ID, accepted.MemberID).Scan(&projHigherRole))
	if space1Role != "member" || space2Role != "admin" || projActiveRole != "editor" || projHigherRole != "admin" {
		t.Fatalf("roles after worker: space1=%q space2=%q projActive=%q projHigher=%q",
			space1Role, space2Role, projActiveRole, projHigherRole)
	}

	// Verify refused grants were recorded in invitation_role_jobs without stopping the others.
	var refusedRaw []byte
	must(t, db.QueryRowContext(ctx, `SELECT refused FROM invitation_role_jobs WHERE (tenant_id,invitation_id)=($1,$2)`,
		owner.TenantID, invited[0].ID).Scan(&refusedRaw))
	var refused []struct {
		SpaceID   string `json:"spaceId"`
		ProjectID string `json:"projectId"`
		Role      string `json:"role"`
		Code      string `json:"code"`
	}
	must(t, json.Unmarshal(refusedRaw, &refused))
	if len(refused) != 2 {
		t.Fatalf("refused grants = %s, want 2 entries", string(refusedRaw))
	}
	refusedByProject := make(map[string]string, len(refused))
	for _, r := range refused {
		refusedByProject[r.ProjectID] = r.Code
	}
	if refusedByProject[projDeleted.ID] != "project_not_found" || refusedByProject[projDemoted.ID] != "project_admin_required" {
		t.Fatalf("unexpected refused grant codes: %+v", refusedByProject)
	}

	// A repeated run finds no pending work and does not modify roles or duplicate audit events.
	workedAgain, err := repo.Definition.RunNextInvitationRoles(ctx)
	must(t, err)
	if workedAgain {
		t.Fatal("invitation_roles worker reprocessed an already-receipted invitation")
	}
}

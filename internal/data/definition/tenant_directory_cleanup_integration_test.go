package definition_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestTenantDirectoryDeactivationPreservesProjectHistoryOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	otherAdmin := foreignDefinitionAdmin(t, repo)
	managedInput := identityfixture.CreateTenantMemberInput{
		Kind: identityfixture.MemberKindHuman, Name: "托管目录成员", Login: "managed-directory-member",
	}
	_, err := repo.Identity.CreateTenantMember(ctx, testSubject(admin), admin.RequestID, managedInput)
	must(t, err)
	_, err = repo.Identity.CreateTenantMember(ctx, testSubject(admin), admin.RequestID, managedInput)
	requireDomainError(t, err, http.StatusConflict, "login_taken")

	// T1 can attach a personal account to each organization without giving
	// either organization's administrator control of the account credentials.
	userID, err := platformid.NewUUIDv7()
	must(t, err)
	localID, err := platformid.NewString()
	must(t, err)
	foreignID, err := platformid.NewString()
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO users (id,name) VALUES ($1,'租户目录成员')`, userID)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id,id,user_id) VALUES ($1,$2,$5),($3,$4,$5)`,
		admin.TenantID, localID, otherAdmin.TenantID, foreignID, userID)
	must(t, err)
	const email, password = "directory-user@example.test", "directory fixture password"
	must(t, repo.Identity.SetAccountContact(ctx, userID, "email", email))
	setup, err := repo.Identity.OperatorPersonalPasswordSetup(ctx, "email", email)
	must(t, err)
	_, err = repo.Identity.CompleteAccountPasswordSetup(ctx, setup.Token, password)
	must(t, err)
	login := identityfixture.PasswordLoginInput{Login: email, Password: password}
	created, err := repo.Identity.TenantMember(ctx, testSubject(admin), localID)
	must(t, err)
	createdID, err := uuid.Parse(created.ID)
	must(t, err)
	if createdID.Version() != 7 || created.TenantID != admin.TenantID || created.Name != "租户目录成员" || !created.Active ||
		created.TenantAdmin || created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() || !created.UpdatedAt.Equal(created.CreatedAt) || created.DisabledAt != nil {
		t.Fatalf("provisioning did not create a new active member with no administrator grant: %+v", created)
	}
	detail, err := repo.Identity.TenantMember(ctx, testSubject(admin), created.ID)
	must(t, err)
	if detail.TenantID != admin.TenantID || detail.CreatedAt.IsZero() || !detail.CreatedAt.Equal(created.CreatedAt) ||
		detail.UpdatedAt.IsZero() || !detail.UpdatedAt.Equal(created.UpdatedAt) || detail.DisabledAt != nil {
		t.Fatalf("member detail did not retain the provisioning timestamp: %+v", detail)
	}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: created.ID, RequestID: "directory-member"}
	resolved, err := repo.Identity.Me(ctx, testSubject(member))
	must(t, err)
	if resolved.ID != member.MemberID {
		t.Fatalf("new member cannot authenticate as active: %+v", resolved)
	}
	_, err = repo.Identity.TenantMembers(ctx, testSubject(member))
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = repo.Identity.TenantMember(ctx, testSubject(member), created.ID)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = repo.Identity.TenantMember(ctx, testSubject(otherAdmin), created.ID)
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
	_, err = repo.Identity.SetTenantMemberActive(ctx, testSubject(member), member.RequestID, admin.MemberID, false)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	foreign, err := repo.Identity.TenantMember(ctx, testSubject(otherAdmin), foreignID)
	must(t, err)
	if foreign.ID == created.ID || foreign.Name != created.Name {
		t.Fatalf("the personal account did not get an independent membership without a global rename: %+v", foreign)
	}
	foreignSession, err := repo.Identity.PasswordLogin(ctx, otherAdmin.TenantID, login)
	must(t, err)
	_, err = repo.Identity.SetTenantMemberActive(ctx, testSubject(otherAdmin), otherAdmin.RequestID, otherAdmin.MemberID, false)
	requireDomainError(t, err, http.StatusConflict, "last_tenant_owner")
	_, err = repo.Identity.SetTenantMemberActive(ctx, testSubject(otherAdmin), otherAdmin.RequestID, member.MemberID, false)
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
	localSession, err := repo.Identity.PasswordLogin(ctx, admin.TenantID, login)
	must(t, err)
	if localSession.MemberID != member.MemberID || foreignSession.MemberID != foreign.ID {
		t.Fatal("password did not resolve to its explicitly selected tenant membership")
	}
	afterLogin, err := repo.Identity.TenantMember(ctx, testSubject(admin), created.ID)
	must(t, err)
	if afterLogin.UpdatedAt.IsZero() || !afterLogin.UpdatedAt.Equal(created.UpdatedAt) {
		t.Fatalf("sign-in changed the tenant membership timestamp: %+v", afterLogin)
	}

	project, err := createDefinitionProject(ctx, repo, admin, configmodel.CreateProjectInput{Name: "租户停用流程验证"})
	must(t, err)
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, projectfixture.NodeFlowDefinition())
	must(t, err)
	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "人类成员创建的工作项", RoleAssignments: map[string][]string{"lead": {admin.MemberID}},
	}, "app-test-human-record")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "admin")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(admin), project.SpaceID, member.MemberID, "admin")
	must(t, err)
	item, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, item.ID, workitemtx.UpdateRecordTxInput{
		Revision: item.Revision, AssigneeIDs: []string{member.MemberID},
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "developer": {admin.MemberID}, "qa": {admin.MemberID, member.MemberID}},
	})
	must(t, err)
	flow, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(admin), project.ID, item.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo.Nodes, admin, project.ID, item.ID, "intake"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("true")},
	})
	must(t, err)
	flow, err = repo.Nodes.ActOnRecordNode(ctx, workItemActor(member), project.ID, item.ID, "verify", workitemmodel.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo.Nodes, member, project.ID, item.ID, "verify"), Attempt: 1, Action: "confirm",
	})
	must(t, err)
	current := requireNodeState(t, flow, "verify", "active")
	if !slices.Equal(current.ConfirmedMemberIDs, []string{member.MemberID}) {
		t.Fatalf("expected the member's active confirmation: %+v", current)
	}
	work, err := repo.WorkItemProjects.MyWork(ctx, workItemActor(member), workitemmodel.MyWorkQuery{})
	must(t, err)
	if len(work.Items) != 1 || work.Items[0].Record.ID != item.ID {
		t.Fatalf("expected the member's pending assignment before deactivation: %+v", work.Items)
	}

	soleAdminProject, err := createDefinitionProject(ctx, repo, member, configmodel.CreateProjectInput{Name: "备用管理员验证"})
	must(t, err)
	_, err = repo.Identity.SetTenantMemberActive(ctx, testSubject(admin), admin.RequestID, member.MemberID, false)
	requireDomainError(t, err, http.StatusConflict, "last_project_admin")
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(member), soleAdminProject.ID, admin.MemberID, "admin")
	must(t, err)
	_, err = repo.Identity.SetTenantMemberActive(ctx, testSubject(admin), admin.RequestID, member.MemberID, false)
	requireDomainError(t, err, http.StatusConflict, "last_space_admin")
	_, err = repo.Identity.ResolveMemberSession(ctx, admin.TenantID, localSession.Token)
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(member), soleAdminProject.SpaceID, admin.MemberID, "admin")
	must(t, err)
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, member.MemberID))
	_, err = repo.OpenPlatform.Applications(ctx, testSubject(member))
	must(t, err)

	stopped, err := repo.Identity.SetTenantMemberActive(ctx, testSubject(admin), admin.RequestID, member.MemberID, false)
	must(t, err)
	if stopped.Active || stopped.ID != created.ID || stopped.TenantID != created.TenantID || stopped.Name != created.Name || !stopped.TenantAdmin ||
		stopped.CreatedAt.IsZero() || !stopped.CreatedAt.Equal(created.CreatedAt) || stopped.DisabledAt == nil || stopped.DisabledAt.Before(created.CreatedAt) ||
		stopped.UpdatedAt.IsZero() || !stopped.UpdatedAt.After(created.UpdatedAt) || stopped.UpdatedAt.Before(*stopped.DisabledAt) {
		t.Fatalf("deactivation changed historical member identity or left it active: %+v", stopped)
	}
	unchanged, err := repo.Identity.SetTenantMemberActive(ctx, testSubject(admin), admin.RequestID, member.MemberID, false)
	must(t, err)
	if unchanged.DisabledAt == nil || !unchanged.DisabledAt.Equal(*stopped.DisabledAt) ||
		unchanged.UpdatedAt.IsZero() || !unchanged.UpdatedAt.Equal(stopped.UpdatedAt) {
		t.Fatalf("repeating deactivation changed its timestamp: %+v", unchanged)
	}
	_, err = repo.Identity.Me(ctx, testSubject(member))
	requireDomainError(t, err, http.StatusForbidden, "tenant_membership_required")
	_, err = repo.Identity.ResolveMemberSession(ctx, admin.TenantID, localSession.Token)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_member_session")
	_, err = repo.Identity.PasswordLogin(ctx, admin.TenantID, login)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_login_credentials")
	_, err = repo.Identity.ResolveMemberSession(ctx, otherAdmin.TenantID, foreignSession.Token)
	must(t, err)
	_, err = repo.OpenPlatform.Applications(ctx, testSubject(member))
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = repo.WorkItems.Workspace(ctx, workItemActor(member), project.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.Definition.SpaceMembers(ctx, definitionActorForTest(member), project.SpaceID)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	_, err = createDefinitionProject(ctx, repo, member, configmodel.CreateProjectInput{Name: "禁用成员不能新建"})
	requireDomainError(t, err, http.StatusForbidden, "tenant_membership_required")
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "admin")
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(admin), project.SpaceID, member.MemberID, "admin")
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, admin.MemberID, "editor")
	requireDomainError(t, err, http.StatusConflict, "last_project_admin")
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(admin), project.SpaceID, admin.MemberID, "member")
	requireDomainError(t, err, http.StatusConflict, "last_space_admin")
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "禁用成员不能接收新指派", AssigneeIDs: []string{member.MemberID},
	}, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_assignee")
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "禁用成员不能接收流程角色", RoleAssignments: map[string][]string{"lead": {member.MemberID}},
	}, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_member")
	projects, err := repo.Definition.Projects(ctx, definitionActorForTest(member))
	must(t, err)
	spaces, err := repo.Definition.Spaces(ctx, definitionActorForTest(member))
	must(t, err)
	work, err = repo.WorkItemProjects.MyWork(ctx, workItemActor(member), workitemmodel.MyWorkQuery{})
	must(t, err)
	if len(projects)+len(spaces)+len(work.Items) != 0 {
		t.Fatal("disabled member still receives project, space or assignment listings")
	}
	listed, err := repo.Identity.TenantMembers(ctx, testSubject(admin))
	must(t, err)
	if !slices.ContainsFunc(listed, func(candidate identityfixture.TenantMember) bool {
		return candidate.ID == member.MemberID && candidate.TenantID == admin.TenantID && !candidate.Active &&
			!candidate.CreatedAt.IsZero() && candidate.CreatedAt.Equal(created.CreatedAt) &&
			!candidate.UpdatedAt.IsZero() && candidate.UpdatedAt.Equal(stopped.UpdatedAt) &&
			candidate.DisabledAt != nil && candidate.DisabledAt.Equal(*stopped.DisabledAt)
	}) {
		t.Fatalf("directory lost its disabled member entry: %+v", listed)
	}
	record, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, item.ID)
	must(t, err)
	if !slices.Equal(record.AssigneeIDs, []string{member.MemberID}) {
		t.Fatalf("deactivation lost the existing assignment: %+v", record.AssigneeIDs)
	}
	afterDisable, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(admin), project.ID, item.ID)
	must(t, err)
	stage := requireNodeState(t, afterDisable, "verify", "active")
	prior := requireNodeAttempt(t, afterDisable, "verify", 1)
	if afterDisable.Revision != flow.Revision+1 || len(stage.ConfirmedMemberIDs) != 0 || len(prior.Votes) != 1 || prior.Votes[0].RevokedAt == nil {
		t.Fatalf("deactivation did not revoke only the live vote while retaining its history: %+v", prior)
	}
	history, err := repo.WorkItems.RecordHistory(ctx, workItemActor(admin), project.ID, item.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if !slices.ContainsFunc(history.Items, func(event workitemmodel.RecordHistoryEntry) bool {
		return event.Type == "work_item.node_confirmed" && event.Actor.ID == member.MemberID && event.Actor.Name == created.Name
	}) {
		t.Fatal("deactivation removed historical actor attribution")
	}

	activated, err := repo.Identity.SetTenantMemberActive(ctx, testSubject(admin), admin.RequestID, member.MemberID, true)
	must(t, err)
	if !activated.Active || activated.ID != member.MemberID || activated.TenantID != admin.TenantID ||
		activated.DisabledAt != nil || activated.CreatedAt.IsZero() || !activated.CreatedAt.Equal(created.CreatedAt) ||
		activated.UpdatedAt.IsZero() || !activated.UpdatedAt.After(stopped.UpdatedAt) {
		t.Fatalf("explicit activation did not restore the membership: %+v", activated)
	}
	_, err = repo.Identity.ResolveMemberSession(ctx, admin.TenantID, localSession.Token)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_member_session")
	newSession, err := repo.Identity.PasswordLogin(ctx, admin.TenantID, login)
	must(t, err)
	if newSession.Token == localSession.Token || newSession.MemberID != created.ID {
		t.Fatal("reactivation did not require a new member session")
	}
	_, err = repo.WorkItems.Workspace(ctx, workItemActor(member), project.ID)
	must(t, err)
}

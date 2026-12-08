package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/identityfixture"
)

func exerciseTenantDirectory(t *testing.T, repo *store.Store, admin, otherAdmin store.Principal) {
	t.Helper()
	ctx := t.Context()
	input := identityfixture.CreateTenantMemberInput{Kind: identityfixture.MemberKindHuman, Name: "  租户目录成员  ", Issuer: "https://identity.example.test/ones", Subject: "directory-subject"}
	created, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, input)
	must(t, err)
	createdID, err := uuid.Parse(created.ID)
	must(t, err)
	if createdID.Version() != 7 || created.TenantID != admin.TenantID || created.Name != "租户目录成员" || !created.Active ||
		created.TenantAdmin || created.CreatedAt == nil || created.UpdatedAt == nil || !created.UpdatedAt.Equal(*created.CreatedAt) || created.DisabledAt != nil {
		t.Fatalf("provisioning did not create a new active member with no administrator grant: %+v", created)
	}
	detail, err := identityServiceForTest(repo).TenantMember(ctx, identitySubjectForTest(admin), created.ID)
	must(t, err)
	if detail.TenantID != admin.TenantID || detail.CreatedAt == nil || !detail.CreatedAt.Equal(*created.CreatedAt) ||
		detail.UpdatedAt == nil || !detail.UpdatedAt.Equal(*created.UpdatedAt) || detail.DisabledAt != nil {
		t.Fatalf("member detail did not retain the provisioning timestamp: %+v", detail)
	}
	member := store.Principal{TenantID: admin.TenantID, MemberID: created.ID, RequestID: "directory-member"}
	active, err := repo.ActiveTenantMember(ctx, member)
	must(t, err)
	if !active {
		t.Fatal("new member cannot authenticate as active")
	}
	_, err = identityServiceForTest(repo).TenantMembers(ctx, identitySubjectForTest(member))
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = identityServiceForTest(repo).TenantMember(ctx, identitySubjectForTest(member), created.ID)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = identityServiceForTest(repo).TenantMember(ctx, identitySubjectForTest(otherAdmin), created.ID)
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(member), member.RequestID, admin.MemberID, false)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(admin), admin.RequestID, input)
	requireDomainError(t, err, http.StatusConflict, "tenant_member_already_exists")
	localAlias := input
	localAlias.Name = "第二租户试图改名"
	foreign, err := identityServiceForTest(repo).CreateTenantMember(ctx, identitySubjectForTest(otherAdmin), otherAdmin.RequestID, localAlias)
	must(t, err)
	if foreign.ID == created.ID || foreign.Name != created.Name {
		t.Fatalf("the same subject did not get an independent membership without a global rename: %+v", foreign)
	}
	foreignSession, err := identityServiceForTest(repo).CreateMemberSession(ctx, otherAdmin.TenantID, input.Issuer, input.Subject, identityfixture.MemberSessionProvider{})
	must(t, err)
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(otherAdmin), otherAdmin.RequestID, otherAdmin.MemberID, false)
	requireDomainError(t, err, http.StatusConflict, "last_tenant_admin")
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(otherAdmin), otherAdmin.RequestID, member.MemberID, false)
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
	localSession, err := identityServiceForTest(repo).CreateMemberSession(ctx, admin.TenantID, input.Issuer, input.Subject, identityfixture.MemberSessionProvider{})
	must(t, err)
	if localSession.MemberID != member.MemberID || foreignSession.MemberID != foreign.ID {
		t.Fatal("subject did not resolve to its explicitly selected tenant membership")
	}
	afterLogin, err := identityServiceForTest(repo).TenantMember(ctx, identitySubjectForTest(admin), created.ID)
	must(t, err)
	if afterLogin.UpdatedAt == nil || !afterLogin.UpdatedAt.Equal(*created.UpdatedAt) {
		t.Fatalf("sign-in changed the tenant membership timestamp: %+v", afterLogin)
	}

	project, item := createApplicationNodeProject(t, repo, admin, "租户停用流程验证")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "admin")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), project.SpaceID, member.MemberID, "admin")
	must(t, err)
	item, err = updateRecordForTest(repo, ctx, admin, project.ID, item.ID, store.UpdateRecordInput{
		Revision: item.Revision, AssigneeIDs: []string{member.MemberID},
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "developer": {admin.MemberID}, "qa": {admin.MemberID, member.MemberID}},
	})
	must(t, err)
	flow, err := repo.ActOnRecordNode(ctx, admin, project.ID, item.ID, "intake", store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, admin, project.ID, item.ID, "intake"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("true")},
	})
	must(t, err)
	flow, err = repo.ActOnRecordNode(ctx, member, project.ID, item.ID, "verify", store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, member, project.ID, item.ID, "verify"), Attempt: 1, Action: "confirm",
	})
	must(t, err)
	current := requireNodeState(t, flow, "verify", "active")
	if !slices.Equal(current.ConfirmedMemberIDs, []string{member.MemberID}) {
		t.Fatalf("expected the member's active confirmation: %+v", current)
	}
	work, err := readWorkItemMyWork(repo, ctx, member, store.MyWorkQuery{})
	must(t, err)
	if len(work.Items) != 1 || work.Items[0].Record.ID != item.ID {
		t.Fatalf("expected the member's pending assignment before deactivation: %+v", work.Items)
	}

	soleAdminProject, err := createProjectInOwnSpace(repo, ctx, member, store.CreateProjectInput{Name: "备用管理员验证"})
	must(t, err)
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, member.MemberID, false)
	requireDomainError(t, err, http.StatusConflict, "last_project_admin")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(member), soleAdminProject.ID, admin.MemberID, "admin")
	must(t, err)
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, member.MemberID, false)
	requireDomainError(t, err, http.StatusConflict, "last_space_admin")
	_, err = identityServiceForTest(repo).ResolveMemberSession(ctx, localSession.Token)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(member), soleAdminProject.SpaceID, admin.MemberID, "admin")
	must(t, err)
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, member.MemberID))
	_, err = openPlatformTestService(repo).Applications(ctx, openPlatformSubject(member))
	must(t, err)

	stopped, err := identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, member.MemberID, false)
	must(t, err)
	if stopped.Active || stopped.ID != created.ID || stopped.TenantID != created.TenantID || stopped.Name != created.Name || !stopped.TenantAdmin ||
		stopped.CreatedAt == nil || !stopped.CreatedAt.Equal(*created.CreatedAt) || stopped.DisabledAt == nil || stopped.DisabledAt.Before(*created.CreatedAt) ||
		stopped.UpdatedAt == nil || !stopped.UpdatedAt.After(*created.UpdatedAt) || stopped.UpdatedAt.Before(*stopped.DisabledAt) {
		t.Fatalf("deactivation changed historical member identity or left it active: %+v", stopped)
	}
	unchanged, err := identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, member.MemberID, false)
	must(t, err)
	if unchanged.DisabledAt == nil || !unchanged.DisabledAt.Equal(*stopped.DisabledAt) ||
		unchanged.UpdatedAt == nil || !unchanged.UpdatedAt.Equal(*stopped.UpdatedAt) {
		t.Fatalf("repeating deactivation changed its timestamp: %+v", unchanged)
	}
	active, err = repo.ActiveTenantMember(ctx, member)
	must(t, err)
	if active {
		t.Fatal("deactivated member still passes active authentication lookup")
	}
	_, err = identityServiceForTest(repo).ResolveMemberSession(ctx, localSession.Token)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_member_session")
	_, err = identityServiceForTest(repo).CreateMemberSession(ctx, admin.TenantID, input.Issuer, input.Subject, identityfixture.MemberSessionProvider{})
	requireDomainError(t, err, http.StatusForbidden, "member_identity_not_bound")
	_, err = identityServiceForTest(repo).ResolveMemberSession(ctx, foreignSession.Token)
	must(t, err)
	_, err = openPlatformTestService(repo).Applications(ctx, openPlatformSubject(member))
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = readWorkItemWorkspace(repo, ctx, member, project.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = definitionServiceForTest(repo).SpaceMembers(ctx, definitionActorForTest(member), project.SpaceID)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	_, err = createProjectInOwnSpace(repo, ctx, member, store.CreateProjectInput{Name: "禁用成员不能新建"})
	requireDomainError(t, err, http.StatusForbidden, "tenant_membership_required")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "admin")
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), project.SpaceID, member.MemberID, "admin")
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, admin.MemberID, "editor")
	requireDomainError(t, err, http.StatusConflict, "last_project_admin")
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), project.SpaceID, admin.MemberID, "member")
	requireDomainError(t, err, http.StatusConflict, "last_space_admin")
	_, err = createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "禁用成员不能接收新指派", AssigneeIDs: []string{member.MemberID},
	}, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_assignee")
	_, err = createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "禁用成员不能接收流程角色", RoleAssignments: map[string][]string{"lead": {member.MemberID}},
	}, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_member")
	projects, err := definitionServiceForTest(repo).Projects(ctx, definitionActorForTest(member))
	must(t, err)
	spaces, err := definitionServiceForTest(repo).Spaces(ctx, definitionActorForTest(member))
	must(t, err)
	work, err = readWorkItemMyWork(repo, ctx, member, store.MyWorkQuery{})
	must(t, err)
	if len(projects)+len(spaces)+len(work.Items) != 0 {
		t.Fatal("disabled member still receives project, space or assignment listings")
	}
	listed, err := identityServiceForTest(repo).TenantMembers(ctx, identitySubjectForTest(admin))
	must(t, err)
	if !slices.ContainsFunc(listed, func(candidate identityfixture.TenantMember) bool {
		return candidate.ID == member.MemberID && candidate.TenantID == admin.TenantID && !candidate.Active &&
			candidate.CreatedAt != nil && candidate.CreatedAt.Equal(*created.CreatedAt) &&
			candidate.UpdatedAt != nil && candidate.UpdatedAt.Equal(*stopped.UpdatedAt) &&
			candidate.DisabledAt != nil && candidate.DisabledAt.Equal(*stopped.DisabledAt)
	}) {
		t.Fatalf("directory lost its disabled member entry: %+v", listed)
	}
	record, err := readWorkItemRecord(repo, ctx, admin, project.ID, item.ID)
	must(t, err)
	if !slices.Equal(record.AssigneeIDs, []string{member.MemberID}) {
		t.Fatalf("deactivation lost the existing assignment: %+v", record.AssigneeIDs)
	}
	afterDisable, err := repo.RecordNodeFlow(ctx, admin, project.ID, item.ID)
	must(t, err)
	stage := requireNodeState(t, afterDisable, "verify", "active")
	prior := requireNodeAttempt(t, afterDisable, "verify", 1)
	if afterDisable.Revision != flow.Revision+1 || len(stage.ConfirmedMemberIDs) != 0 || len(prior.Votes) != 1 || prior.Votes[0].RevokedAt == nil {
		t.Fatalf("deactivation did not revoke only the live vote while retaining its history: %+v", prior)
	}
	history, err := readWorkItemRecordHistory(repo, ctx, admin, project.ID, item.ID, store.RecordPageQuery{})
	must(t, err)
	if !slices.ContainsFunc(history.Items, func(event store.RecordHistoryEntry) bool {
		return event.Type == "work_item.node_confirmed" && event.Actor.ID == member.MemberID && event.Actor.Name == created.Name
	}) {
		t.Fatal("deactivation removed historical actor attribution")
	}

	activated, err := identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, member.MemberID, true)
	must(t, err)
	if !activated.Active || activated.ID != member.MemberID || activated.TenantID != admin.TenantID ||
		activated.DisabledAt != nil || activated.CreatedAt == nil || !activated.CreatedAt.Equal(*created.CreatedAt) ||
		activated.UpdatedAt == nil || !activated.UpdatedAt.After(*stopped.UpdatedAt) {
		t.Fatalf("explicit activation did not restore the membership: %+v", activated)
	}
	_, err = identityServiceForTest(repo).ResolveMemberSession(ctx, localSession.Token)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_member_session")
	newSession, err := identityServiceForTest(repo).CreateMemberSession(ctx, admin.TenantID, input.Issuer, input.Subject, identityfixture.MemberSessionProvider{})
	must(t, err)
	if newSession.Token == localSession.Token || newSession.MemberID != created.ID {
		t.Fatal("reactivation did not require a new member session")
	}
	_, err = readWorkItemWorkspace(repo, ctx, member, project.ID)
	must(t, err)
}

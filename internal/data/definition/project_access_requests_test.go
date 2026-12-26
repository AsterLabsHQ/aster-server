package definition_test

import (
	"net/http"
	"sync"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	definitionquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectAccessRequestsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	repo := world.Definition
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	foreign := definitionActorForTest(permissionGroupFixture(t, world, admin))
	owner := definitionActorForTest(admin)
	member := func(id string) definitionbiz.Actor {
		return definitionActorForTest(testworld.Actor{TenantID: admin.TenantID, MemberID: id})
	}
	applicant, reviewer, peer, outsider := member("lin"), member("chen"), member("zhou"), member("fang")
	space, err := repo.CreateSpace(ctx, owner, "项目申请测试")
	must(t, err)
	for _, person := range []definitionbiz.Actor{applicant, reviewer, peer} {
		_, err = repo.SetSpaceMember(ctx, owner, space.ID, person.MemberID(), "member")
		must(t, err)
	}
	project, err := repo.CreateProject(ctx, owner, definitionbiz.CreateProjectInput{SpaceID: space.ID, Name: "协作项目"})
	must(t, err)
	pid := project.ID
	setEnabled := func(enabled bool) {
		t.Helper()
		settings, err := repo.UpdateProjectSettings(ctx, owner, pid, definitionbiz.UpdateProjectSettingsInput{
			ExpectedName: project.Name, Name: project.Name, AccessRequestsEnabled: &enabled,
		})
		must(t, err)
		if settings.AccessRequestsEnabled != enabled {
			t.Fatalf("switch: %+v", settings)
		}
	}
	_, err = repo.ProjectAccessAvailability(ctx, applicant, pid)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	setEnabled(true)
	settings, err := repo.UpdateProjectSettings(ctx, owner, pid, definitionbiz.UpdateProjectSettingsInput{ExpectedName: project.Name, Name: "新名称"})
	must(t, err)
	if !settings.AccessRequestsEnabled {
		t.Fatal("legacy save disabled intake")
	}
	project.Name = settings.Name
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, reviewer.MemberID(), "admin")
	must(t, err)
	_, err = repo.SetProjectMember(ctx, reviewer, pid, peer.MemberID(), "viewer")
	requireStatus(t, err, http.StatusNotFound)
	input := definitionbiz.SubmitProjectAccessRequestInput{RequestedRole: "viewer", Reason: "  private-marker  "}
	for _, person := range []definitionbiz.Actor{outsider, foreign} {
		_, err = repo.ProjectAccessAvailability(ctx, person, pid)
		requireDomainError(t, err, http.StatusNotFound, "project_not_found")
		_, err = repo.SubmitProjectAccessRequest(ctx, person, pid, "key", input)
		requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	}
	_, err = repo.ProjectAccessAvailability(ctx, applicant, "missing")
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.SubmitProjectAccessRequest(ctx, owner, pid, "key", input)
	requireDomainError(t, err, http.StatusConflict, "project_access_request_already_member")
	app := definitionActorForTest(testworld.Actor{TenantID: admin.TenantID, AppID: "app", InstallationID: "install"})
	delegated, err := authz.NewAgentDelegatedSubject(peer.Subject, applicant.Subject, pid, "run", 1)
	must(t, err)
	for _, person := range []definitionbiz.Actor{app, {Subject: delegated}} {
		_, err = repo.ProjectAccessAvailability(ctx, person, pid)
		requireStatus(t, err, http.StatusForbidden)
		_, err = repo.SubmitProjectAccessRequest(ctx, person, pid, "key", input)
		requireStatus(t, err, http.StatusForbidden)
	}
	_, err = db.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id,id,kind,name) VALUES ($1,'robot','agent','机器人')`, admin.TenantID)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO space_members (tenant_id,space_id,member_id,role) VALUES ($1,$2,'robot','admin')`, admin.TenantID, space.ID)
	must(t, err)
	_, err = repo.ProjectAccessAvailability(ctx, member("robot"), pid)
	requireStatus(t, err, http.StatusNotFound)
	available, err := repo.ProjectAccessAvailability(ctx, applicant, pid)
	must(t, err)
	if available.ProjectName != project.Name || available.Member || !available.CanRequest || available.PendingRequestID != "" {
		t.Fatalf("availability: %+v", available)
	}
	var requests [2]definitionbiz.ProjectAccessRequest
	var failures [2]error
	var wg sync.WaitGroup
	for i := range requests {
		wg.Go(func() {
			requests[i], failures[i] = repo.SubmitProjectAccessRequest(ctx, applicant, pid, "key", input)
		})
	}
	wg.Wait()
	for _, err := range failures {
		must(t, err)
	}
	first := requests[0]
	if first.ID == "" || first.ID != requests[1].ID || first.Status != "pending" || first.Reason != "private-marker" || first.Revision != 1 {
		t.Fatalf("submission: %+v", requests)
	}
	available, err = repo.ProjectAccessAvailability(ctx, applicant, pid)
	must(t, err)
	if available.CanRequest || available.PendingRequestID != first.ID {
		t.Fatalf("pending: %+v", available)
	}
	_, err = repo.SubmitProjectAccessRequest(ctx, applicant, pid, "key", definitionbiz.SubmitProjectAccessRequestInput{RequestedRole: "editor"})
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
	_, err = repo.SubmitProjectAccessRequest(ctx, applicant, pid, "another-key", input)
	requireDomainError(t, err, http.StatusConflict, "project_access_request_pending")
	var recipients int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM member_project_access_notifications
		WHERE (tenant_id,project_id,request_id)=($1,$2,$3) AND kind='project_access_review'`, admin.TenantID, pid, first.ID).Scan(&recipients))
	if recipients != 2 {
		t.Fatalf("expected two distinct human reviewers, got %d", recipients)
	}
	review := definitionquery.ProjectAccessRequestQuery{View: "review"}
	page, err := repo.ProjectAccessRequests(ctx, reviewer, pid, review)
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != first.ID {
		t.Fatalf("pending review: %+v", page)
	}
	withdraw := definitionbiz.WithdrawProjectAccessRequestInput{ExpectedRevision: 1}
	reject := definitionbiz.DecideProjectAccessRequestInput{Decision: "reject", ExpectedRevision: 1}
	for _, person := range []definitionbiz.Actor{peer, outsider, foreign, member("robot")} {
		_, err = repo.ProjectAccessRequestDetail(ctx, person, pid, first.ID)
		requireDomainError(t, err, http.StatusNotFound, "project_not_found")
		_, err = repo.ProjectAccessRequests(ctx, person, pid, review)
		requireStatus(t, err, http.StatusNotFound)
		_, err = repo.WithdrawProjectAccessRequest(ctx, person, pid, first.ID, withdraw)
		requireStatus(t, err, http.StatusNotFound)
		_, err = repo.DecideProjectAccessRequest(ctx, person, pid, first.ID, reject)
		requireStatus(t, err, http.StatusNotFound)
	}
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, reviewer.MemberID(), "member")
	must(t, err)
	_, err = repo.DecideProjectAccessRequest(ctx, reviewer, pid, first.ID, reject)
	requireStatus(t, err, http.StatusNotFound)
	setEnabled(false)
	rejected, err := repo.DecideProjectAccessRequest(ctx, owner, pid, first.ID, reject)
	must(t, err)
	if rejected.Status != "rejected" || rejected.Revision != 2 || rejected.DecidedByMemberID != admin.MemberID {
		t.Fatalf("rejection: %+v", rejected)
	}
	own, err := repo.ProjectAccessRequestDetail(ctx, applicant, pid, first.ID)
	must(t, err)
	replayed, err := repo.SubmitProjectAccessRequest(ctx, applicant, pid, "key", input)
	must(t, err)
	for _, result := range []definitionbiz.ProjectAccessRequest{own, replayed} {
		if result.Status != "rejected" || result.DecidedByMemberID != "" || result.DecidedByName != "" {
			t.Fatalf("result exposed reviewer: %+v", result)
		}
	}
	inbox, err := world.Notifications.MemberNotifications(ctx, applicant.Subject, notificationbiz.MemberNotificationQuery{
		ProjectID: pid, Kind: "project_access_result",
	})
	must(t, err)
	if len(inbox.Items) != 1 || inbox.Items[0].Status != "rejected" || inbox.Items[0].TriggerActor != nil {
		t.Fatalf("rejection notice: %+v", inbox)
	}
	notice := inbox.Items[0]
	marked, err := world.Notifications.MarkMemberNotificationRead(ctx, applicant.Subject, notice.ID, notice.MergeCount)
	must(t, err)
	if marked.ReadAt == nil || marked.Status != "rejected" || marked.TriggerActor != nil {
		t.Fatalf("rejection acknowledgement without project membership: %+v", marked)
	}
	_, err = repo.SubmitProjectAccessRequest(ctx, applicant, pid, "key-2", input)
	requireStatus(t, err, http.StatusNotFound)
	setEnabled(true)
	second, err := repo.SubmitProjectAccessRequest(ctx, applicant, pid, "key-2", input)
	must(t, err)
	_, err = repo.WithdrawProjectAccessRequest(ctx, applicant, pid, second.ID, withdraw)
	must(t, err)
	_, err = repo.DecideProjectAccessRequest(ctx, owner, pid, second.ID, reject)
	requireStatus(t, err, http.StatusConflict)
	history := definitionquery.ProjectAccessRequestQuery{Limit: 1}
	page, err = repo.ProjectAccessRequests(ctx, applicant, pid, history)
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].Status != "withdrawn" || page.NextCursor == "" {
		t.Fatalf("withdrawal: %+v", page)
	}
	history.Cursor = page.NextCursor
	_, err = repo.ProjectAccessRequests(ctx, peer, pid, history)
	requireStatus(t, err, http.StatusBadRequest)
	page, err = repo.ProjectAccessRequests(ctx, applicant, pid, history)
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != first.ID || page.Items[0].DecidedByMemberID != "" || page.NextCursor != "" {
		t.Fatalf("own history: %+v", page)
	}
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, reviewer.MemberID(), "admin")
	must(t, err)
	third, err := repo.SubmitProjectAccessRequest(ctx, applicant, pid, "key-3", input)
	must(t, err)
	approve := definitionbiz.DecideProjectAccessRequestInput{Decision: "approve", ExpectedRevision: 1, GrantedRole: "editor"}
	_, err = world.Identity.SetTenantMemberActive(ctx, owner.Subject, owner.RequestID, applicant.MemberID(), false)
	must(t, err)
	_, err = repo.DecideProjectAccessRequest(ctx, reviewer, pid, third.ID, approve)
	requireDomainError(t, err, http.StatusConflict, "project_access_request_applicant_inactive")
	_, err = world.Identity.SetTenantMemberActive(ctx, owner.Subject, owner.RequestID, applicant.MemberID(), true)
	must(t, err)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT reject_access_event
		CHECK (event_type <> 'project.access_request_decided') NOT VALID`)
	must(t, err)
	if _, err := repo.DecideProjectAccessRequest(ctx, reviewer, pid, third.ID, approve); err == nil {
		t.Fatal("a failed outbox insert committed an approval")
	}
	available, err = repo.ProjectAccessAvailability(ctx, applicant, pid)
	must(t, err)
	if available.Member || available.PendingRequestID != third.ID {
		t.Fatalf("rollback: %+v", available)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT reject_access_event`)
	must(t, err)
	for range 2 {
		approved, err := repo.DecideProjectAccessRequest(ctx, reviewer, pid, third.ID, approve)
		must(t, err)
		if approved.Status != "approved" || approved.GrantedRole != "editor" || approved.RequestedRole != "viewer" {
			t.Fatalf("approval: %+v", approved)
		}
	}
	var role string
	var membershipEvents, results, leaks int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT role FROM project_members WHERE (tenant_id,project_id,member_id)=($1,$2,$3)),
		(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2) AND event_type='project.member_added'),
		(SELECT count(*) FROM member_project_access_notifications WHERE (tenant_id,project_id,request_id)=($1,$2,$4) AND kind='project_access_result'),
		(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)
			AND event_type LIKE 'project.access_request_%' AND (customer_visible OR payload::text LIKE '%private-marker%'))`,
		admin.TenantID, pid, applicant.MemberID(), third.ID).Scan(&role, &membershipEvents, &results, &leaks))
	if role != "editor" || membershipEvents != 1 || results != 1 || leaks != 0 {
		t.Fatalf("role=%s membership events=%d results=%d leaks=%d", role, membershipEvents, results, leaks)
	}
}

func TestProjectAccessDecisionConcurrencyOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db).Definition
	owner := definitionActorForTest(testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID})
	applicant := definitionActorForTest(testworld.Actor{TenantID: owner.TenantID(), MemberID: "lin"})
	spaceAdmin := definitionActorForTest(testworld.Actor{TenantID: owner.TenantID(), MemberID: "chen"})
	space, err := repo.CreateSpace(ctx, owner, "审批并发")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, applicant.MemberID(), "member")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, spaceAdmin.MemberID(), "admin")
	must(t, err)
	enabled := true
	create := func(name string) (definitionbiz.Project, definitionbiz.ProjectAccessRequest) {
		t.Helper()
		project, err := repo.CreateProject(ctx, owner, definitionbiz.CreateProjectInput{SpaceID: space.ID, Name: name})
		must(t, err)
		_, err = repo.UpdateProjectSettings(ctx, spaceAdmin, project.ID, definitionbiz.UpdateProjectSettingsInput{
			Name: project.Name, ExpectedName: project.Name, AccessRequestsEnabled: &enabled,
		})
		must(t, err)
		request, err := repo.SubmitProjectAccessRequest(ctx, applicant, project.ID, "key", definitionbiz.SubmitProjectAccessRequestInput{RequestedRole: "editor"})
		must(t, err)
		return project, request
	}
	approve := definitionbiz.DecideProjectAccessRequestInput{Decision: "approve", ExpectedRevision: 1}
	reject := definitionbiz.DecideProjectAccessRequestInput{Decision: "reject", ExpectedRevision: 1}
	project, request := create("审批竞争")
	var outcomes [2]definitionbiz.ProjectAccessRequest
	var failures [2]error
	var wg sync.WaitGroup
	wg.Go(func() {
		outcomes[0], failures[0] = repo.DecideProjectAccessRequest(ctx, owner, project.ID, request.ID, approve)
	})
	wg.Go(func() {
		outcomes[1], failures[1] = repo.DecideProjectAccessRequest(ctx, spaceAdmin, project.ID, request.ID, reject)
	})
	wg.Wait()
	if (failures[0] == nil) == (failures[1] == nil) {
		t.Fatalf("expected one decision: %+v %v", outcomes, failures)
	}
	for _, err := range failures {
		if err != nil {
			requireDomainError(t, err, http.StatusConflict, "stale_project_access_request")
		}
	}
	var results int
	var joined bool
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM member_project_access_notifications WHERE (tenant_id,project_id,request_id)=($1,$2,$3) AND kind='project_access_result'),
		EXISTS (SELECT 1 FROM project_members WHERE (tenant_id,project_id,member_id)=($1,$2,$4))`,
		owner.TenantID(), project.ID, request.ID, applicant.MemberID()).Scan(&results, &joined))
	if results != 1 || joined != (failures[0] == nil) {
		t.Fatalf("decision side effects: %d results, membership %v", results, joined)
	}

	project, request = create("直接授予")
	_, err = repo.SetProjectMember(ctx, owner, project.ID, applicant.MemberID(), "viewer")
	must(t, err)
	_, err = repo.DecideProjectAccessRequest(ctx, owner, project.ID, request.ID, approve)
	requireStatus(t, err, http.StatusConflict)
	assertClosed := func(projectID, requestID string) {
		t.Helper()
		closed, err := repo.ProjectAccessRequestDetail(ctx, applicant, projectID, requestID)
		must(t, err)
		if closed.Status != "closed" || closed.Revision != 2 || closed.DecidedAt == nil || closed.GrantedRole != "" {
			t.Fatalf("expected automatic closure: %+v", closed)
		}
		var pending int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM member_project_access_notifications
			WHERE (tenant_id,project_id,request_id)=($1,$2,$3) AND status='pending'`,
			owner.TenantID(), projectID, requestID).Scan(&pending))
		if pending != 0 {
			t.Fatalf("%d pending notices after closure", pending)
		}
	}
	assertClosed(project.ID, request.ID)

	project, request = create("邀请授予")
	_, err = db.ExecContext(ctx, `INSERT INTO invitation_role_jobs (tenant_id,invitation_id,inviter_member_id,member_id,role_grants)
		VALUES ($1,'01965555-0000-7000-8000-000000000010',$2,$3,
			jsonb_build_array(jsonb_build_object('projectId',$4::text,'role','viewer')))`,
		owner.TenantID(), owner.MemberID(), applicant.MemberID(), project.ID)
	must(t, err)
	worked, err := repo.RunNextInvitationRoles(ctx)
	must(t, err)
	if !worked {
		t.Fatal("invitation grant was not processed")
	}
	assertClosed(project.ID, request.ID)

	// An older writer can grant membership without closing the request during rollout.
	for _, role := range []string{"viewer", "admin"} {
		project, request = create("已有角色-" + role)
		_, err = db.ExecContext(ctx, `INSERT INTO project_members (tenant_id,project_id,member_id,role)
			VALUES ($1,$2,$3,$4)`, owner.TenantID(), project.ID, applicant.MemberID(), role)
		must(t, err)
		_, err = repo.DecideProjectAccessRequest(ctx, owner, project.ID, request.ID, approve)
		must(t, err)
		var got string
		must(t, db.QueryRowContext(ctx, `SELECT role FROM project_members WHERE (tenant_id,project_id,member_id)=($1,$2,$3)`,
			owner.TenantID(), project.ID, applicant.MemberID()).Scan(&got))
		if role == "viewer" && got != "editor" || role == "admin" && got != "admin" {
			t.Fatalf("approval changed %s to %s", role, got)
		}
	}

	project, request = create("项目回收")
	err = repo.RemoveSpaceMember(ctx, owner, space.ID, applicant.MemberID())
	must(t, err)
	_, err = repo.ProjectAccessRequestDetail(ctx, applicant, project.ID, request.ID)
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.DecideProjectAccessRequest(ctx, owner, project.ID, request.ID, approve)
	requireDomainError(t, err, http.StatusConflict, "project_access_request_applicant_inactive")
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, applicant.MemberID(), "member")
	must(t, err)
	deleted, err := repo.DeleteProject(ctx, owner, project.ID, project.LifecycleRevision)
	must(t, err)
	_, err = repo.ProjectAccessAvailability(ctx, applicant, project.ID)
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.RestoreProjectFromRecycleBin(ctx, owner, project.ID, deleted.Revision)
	must(t, err)
	assertClosed(project.ID, request.ID)

	project, request = create("空间回收")
	recycled, err := repo.DeleteSpace(ctx, owner, space.ID, definitionbiz.DeleteSpaceInput{Revision: 1, ConfirmName: space.Name})
	must(t, err)
	_, err = repo.ProjectAccessRequestDetail(ctx, applicant, project.ID, request.ID)
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.RestoreSpaceFromRecycleBin(ctx, owner, space.ID, recycled.Revision)
	must(t, err)
	assertClosed(project.ID, request.ID)
}

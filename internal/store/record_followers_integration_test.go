package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestRecordFollowersApplyCurrentReadAccessAndPaginateOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "工作项关注权限")
	must(t, err)
	definition := store.ProjectDefinition{Revision: 1, Types: []store.ProjectWorkItemType{
		{ID: "delivery", Key: "delivery", Name: "交付"},
		{ID: "private", Key: "private", Name: "仅参与者可见", Visibility: "participants"},
	}}
	release := publishDefinitionFixture(t, repo, admin, space.ID, definition)
	makeProject := func(name string) store.Project {
		t.Helper()
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
			Name: name, SpaceID: space.ID,
		}, release.Revision)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
		must(t, err)
		return project
	}
	makeRecord := func(project store.Project, typeID, title string, assignees ...string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: typeID, Title: title, AssigneeIDs: assignees,
		}, "")
		must(t, err)
		return item
	}
	project := makeProject("当前项目")
	otherProject := makeProject("跨项目关注")
	item := makeRecord(project, "delivery", "交付事项", editor.MemberID)
	private := makeRecord(project, "private", "受限事项")
	archived := makeRecord(otherProject, "delivery", "归档事项")
	archived, err = setWorkItemArchived(repo, ctx, admin, otherProject.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, otherProject.ID, archived.ID), true)
	must(t, err)

	workitems := workItemServiceForTest(repo)
	initial, err := workitems.RecordFollowers(ctx, workItemActorForTest(viewer), project.ID, item.ID, workitemfixture.RecordPageQuery{})
	must(t, err)
	if len(initial.Items) != 0 {
		t.Fatalf("creator or assignee was implicitly followed: %+v", initial)
	}
	requireDomainError(t, workitems.SetRecordFollower(ctx, workItemActorForTest(viewer), project.ID, item.ID, editor.MemberID, true),
		http.StatusForbidden, "project_admin_required")
	requireDomainError(t, workitems.SetRecordFollower(ctx, workItemActorForTest(editor), project.ID, item.ID, viewer.MemberID, false),
		http.StatusForbidden, "project_admin_required")
	requireDomainError(t, workitems.SetRecordFollower(ctx, workItemActorForTest(viewer), project.ID, private.ID, "", true),
		http.StatusNotFound, "record_not_found")
	requireDomainError(t, workitems.SetRecordFollower(ctx, workItemActorForTest(admin), project.ID, private.ID, viewer.MemberID, true),
		http.StatusNotFound, "record_follower_member_not_found")
	requireDomainError(t, workitems.SetRecordFollower(ctx, workItemActorForTest(admin), project.ID, item.ID, "zhou", true),
		http.StatusNotFound, "record_follower_member_not_found")

	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT reject_test_follower_event
		CHECK (event_type<>'work_item.followed') NOT VALID`)
	must(t, err)
	if err := workitems.SetRecordFollower(ctx, workItemActorForTest(viewer), project.ID, item.ID, "", true); err == nil {
		t.Fatal("a failed audit unexpectedly accepted the follow")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events DROP CONSTRAINT reject_test_follower_event`)
	must(t, err)
	afterFailure, err := workitems.RecordFollowers(ctx, workItemActorForTest(viewer), project.ID, item.ID, workitemfixture.RecordPageQuery{})
	must(t, err)
	if len(afterFailure.Items) != 0 {
		t.Fatalf("follow relationship escaped the audit rollback: %+v", afterFailure)
	}

	results := make(chan error, 2)
	for range cap(results) {
		go func() {
			results <- workitems.SetRecordFollower(ctx, workItemActorForTest(viewer), project.ID, item.ID, "", true)
		}()
	}
	for range cap(results) {
		must(t, <-results)
	}
	must(t, workitems.SetRecordFollower(ctx, workItemActorForTest(admin), project.ID, item.ID, editor.MemberID, true))
	must(t, workitems.SetRecordFollower(ctx, workItemActorForTest(viewer), otherProject.ID, archived.ID, "", true))
	var auditCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events
		WHERE (tenant_id,project_id,resource_id,event_type,actor_member_id,details->>'memberId')=($1,$2,$3,'work_item.followed',$4,$4)`,
		admin.TenantID, project.ID, item.ID, viewer.MemberID).Scan(&auditCount))
	if auditCount != 1 {
		t.Fatalf("concurrent following produced %d events for one relation", auditCount)
	}

	list, err := workitems.RecordFollowers(ctx, workItemActorForTest(viewer), project.ID, item.ID, workitemfixture.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(list.Items) != 1 || list.Items[0].MemberID != editor.MemberID || list.Items[0].Name == "" ||
		list.Items[0].FollowedAt.IsZero() || list.NextCursor == "" {
		t.Fatalf("incorrect first follower page: %+v", list)
	}
	list, err = workitems.RecordFollowers(ctx, workItemActorForTest(viewer), project.ID, item.ID, workitemfixture.RecordPageQuery{Limit: 1, Cursor: list.NextCursor})
	must(t, err)
	if len(list.Items) != 1 || list.Items[0].MemberID != viewer.MemberID || list.NextCursor != "" {
		t.Fatalf("incorrect next follower page: %+v", list)
	}
	_, err = workitems.RecordFollowers(ctx, workItemActorForTest(viewer), project.ID, item.ID, workitemfixture.RecordPageQuery{Cursor: "**bad**"})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	global, err := workitems.FollowedRecords(ctx, workItemActorForTest(viewer), workitemfixture.FollowedRecordQuery{RecordPageQuery: workitemfixture.RecordPageQuery{Limit: 1}})
	must(t, err)
	if len(global.Items) != 1 || global.NextCursor == "" {
		t.Fatalf("personal pagination did not include both projects: %+v", global)
	}
	next, err := workitems.FollowedRecords(ctx, workItemActorForTest(viewer), workitemfixture.FollowedRecordQuery{RecordPageQuery: workitemfixture.RecordPageQuery{
		Limit: 1, Cursor: global.NextCursor,
	}})
	must(t, err)
	if len(next.Items) != 1 || next.Items[0].RecordID == global.Items[0].RecordID || next.NextCursor != "" {
		t.Fatalf("personal cursor did not continue across projects: %+v", next)
	}
	archivedPage, err := workitems.FollowedRecords(ctx, workItemActorForTest(viewer), workitemfixture.FollowedRecordQuery{ProjectID: otherProject.ID})
	must(t, err)
	if len(archivedPage.Items) != 1 || archivedPage.Items[0].RecordID != archived.ID ||
		archivedPage.Items[0].ArchivedAt == nil || archivedPage.Items[0].ProjectName != otherProject.Name ||
		archivedPage.Items[0].TypeName != "交付" || archivedPage.Items[0].FollowedAt.IsZero() {
		t.Fatalf("archived readable work item was excluded or lost metadata: %+v", archivedPage)
	}

	foreign := otherTenantAdmin(t, db)
	foreignFollows, err := workitems.FollowedRecords(ctx, workItemActorForTest(foreign), workitemfixture.FollowedRecordQuery{ProjectID: otherProject.ID})
	must(t, err)
	if len(foreignFollows.Items) != 0 || foreignFollows.NextCursor != "" {
		t.Fatalf("personal follows crossed the caller's tenant: %+v", foreignFollows)
	}
	mixed := viewer
	mixed.AppID = "unexpected-application"
	_, err = workitems.FollowedRecords(ctx, workItemActorForTest(mixed), workitemfixture.FollowedRecordQuery{})
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, viewer.MemberID, false)
	must(t, err)
	_, err = workitems.FollowedRecords(ctx, workItemActorForTest(viewer), workitemfixture.FollowedRecordQuery{})
	requireDomainError(t, err, http.StatusForbidden, "tenant_membership_required")
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, viewer.MemberID, true)
	must(t, err)
	resumed, err := workitems.FollowedRecords(ctx, workItemActorForTest(viewer), workitemfixture.FollowedRecordQuery{ProjectID: otherProject.ID})
	must(t, err)
	if len(resumed.Items) != 1 || resumed.Items[0].RecordID != archived.ID {
		t.Fatalf("resuming the member did not recover their visible follows: %+v", resumed)
	}

	definition.Types[0].Visibility = "participants"
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)
	_, err = workitems.RecordFollowers(ctx, workItemActorForTest(viewer), project.ID, item.ID, workitemfixture.RecordPageQuery{})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	list, err = workitems.RecordFollowers(ctx, workItemActorForTest(admin), project.ID, item.ID, workitemfixture.RecordPageQuery{})
	must(t, err)
	if len(list.Items) != 1 || list.Items[0].MemberID != editor.MemberID {
		t.Fatalf("dormant follower appeared in the live roster: %+v", list)
	}
	hidden, err := workitems.FollowedRecords(ctx, workItemActorForTest(viewer), workitemfixture.FollowedRecordQuery{ProjectID: project.ID})
	must(t, err)
	if len(hidden.Items) != 0 {
		t.Fatalf("hidden work item appeared in personal follows: %+v", hidden)
	}
	must(t, workitems.SetRecordFollower(ctx, workItemActorForTest(admin), project.ID, item.ID, viewer.MemberID, false))
	var dormantCount, adminUnfollowAudit int
	must(t, db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM record_followers
		WHERE (tenant_id,project_id,record_id,member_id)=($1,$2,$3::uuid,$4)), (SELECT count(*) FROM audit_events
		WHERE (tenant_id,project_id,resource_id,event_type,actor_member_id,details->>'memberId')=($1,$2,$3::uuid::text,'work_item.unfollowed',$5,$4))`,
		admin.TenantID, project.ID, item.ID, viewer.MemberID, admin.MemberID).Scan(&dormantCount, &adminUnfollowAudit))
	if dormantCount != 0 || adminUnfollowAudit != 1 {
		t.Fatalf("admin removal did not clear or attribute the dormant follow: remaining=%d audit=%d", dormantCount, adminUnfollowAudit)
	}
	must(t, deleteWorkItemRecord(repo, ctx, admin, otherProject.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, otherProject.ID, archived.ID)))
	requireDomainError(t, workitems.SetRecordFollower(ctx, workItemActorForTest(viewer), otherProject.ID, archived.ID, "", true),
		http.StatusNotFound, "record_not_found")
	remaining, err := workitems.FollowedRecords(ctx, workItemActorForTest(viewer), workitemfixture.FollowedRecordQuery{})
	must(t, err)
	if len(remaining.Items) != 0 {
		t.Fatalf("deleted work item appeared in personal follows: %+v", remaining)
	}
}

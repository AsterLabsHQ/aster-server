package server_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestRecordFollowersApplyCurrentReadAccessAndPaginateOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "工作项关注权限")
	must(t, err)
	definition := configmodel.ProjectDefinition{Revision: 1, Types: []configmodel.ProjectWorkItemType{
		{ID: "delivery", Key: "delivery", Name: "交付"},
		{ID: "private", Key: "private", Name: "仅参与者可见", Visibility: "participants"},
	}}
	release := publishAPITestTemplate(t, world, admin, space.ID, definition)
	makeProject := func(name string) definitionmodel.Project {
		t.Helper()
		project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID,
		}, release)
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
		must(t, err)
		return project
	}
	makeRecord := func(project definitionmodel.Project, typeID, title string, assignees ...string) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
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
	archived, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), otherProject.ID, archived.ID, lifecycleFixtureRevision(t, world, admin, otherProject.ID, archived.ID), true)
	must(t, err)

	workitems := world.WorkItems
	initial, err := workitems.RecordFollowers(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, workitemfixture.RecordPageQuery{})
	must(t, err)
	if len(initial.Items) != 0 {
		t.Fatalf("creator or assignee was implicitly followed: %+v", initial)
	}
	requireDomainError(t, workitems.SetRecordFollower(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, editor.MemberID, true),
		http.StatusForbidden, "project_admin_required")
	requireDomainError(t, workitems.SetRecordFollower(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID, viewer.MemberID, false),
		http.StatusForbidden, "project_admin_required")
	requireDomainError(t, workitems.SetRecordFollower(ctx, workItemActorForAPITest(t, viewer), project.ID, private.ID, "", true),
		http.StatusNotFound, "record_not_found")
	requireDomainError(t, workitems.SetRecordFollower(ctx, workItemActorForAPITest(t, admin), project.ID, private.ID, viewer.MemberID, true),
		http.StatusNotFound, "record_follower_member_not_found")
	requireDomainError(t, workitems.SetRecordFollower(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, "zhou", true),
		http.StatusNotFound, "record_follower_member_not_found")

	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT reject_test_follower_event
		CHECK (event_type<>'work_item.followed') NOT VALID`)
	must(t, err)
	if err := workitems.SetRecordFollower(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, "", true); err == nil {
		t.Fatal("a failed audit unexpectedly accepted the follow")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events DROP CONSTRAINT reject_test_follower_event`)
	must(t, err)
	afterFailure, err := workitems.RecordFollowers(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, workitemfixture.RecordPageQuery{})
	must(t, err)
	if len(afterFailure.Items) != 0 {
		t.Fatalf("follow relationship escaped the audit rollback: %+v", afterFailure)
	}

	results := make(chan error, 2)
	for range cap(results) {
		go func() {
			results <- workitems.SetRecordFollower(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, "", true)
		}()
	}
	for range cap(results) {
		must(t, <-results)
	}
	must(t, workitems.SetRecordFollower(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, editor.MemberID, true))
	must(t, workitems.SetRecordFollower(ctx, workItemActorForAPITest(t, viewer), otherProject.ID, archived.ID, "", true))
	var auditCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events
		WHERE (tenant_id,project_id,resource_id,event_type,actor_member_id,details->>'memberId')=($1,$2,$3,'work_item.followed',$4,$4)`,
		admin.TenantID, project.ID, item.ID, viewer.MemberID).Scan(&auditCount))
	if auditCount != 1 {
		t.Fatalf("concurrent following produced %d events for one relation", auditCount)
	}

	list, err := workitems.RecordFollowers(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, workitemfixture.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(list.Items) != 1 || list.Items[0].MemberID != editor.MemberID || list.Items[0].Name == "" ||
		list.Items[0].FollowedAt.IsZero() || list.NextCursor == "" {
		t.Fatalf("incorrect first follower page: %+v", list)
	}
	list, err = workitems.RecordFollowers(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, workitemfixture.RecordPageQuery{Limit: 1, Cursor: list.NextCursor})
	must(t, err)
	if len(list.Items) != 1 || list.Items[0].MemberID != viewer.MemberID || list.NextCursor != "" {
		t.Fatalf("incorrect next follower page: %+v", list)
	}
	assertDetailFollow := func(label string, actor testworld.Actor, projectID, recordID string, wantFollowed bool, wantCount int64) {
		t.Helper()
		form, err := workitems.RecordDetailForm(ctx, workItemActorForAPITest(t, actor), projectID, recordID)
		must(t, err)
		if form.Followed == nil || form.FollowerCount == nil || *form.Followed != wantFollowed || *form.FollowerCount != wantCount {
			t.Fatalf("%s detail form follow state = (%v, %v), want (%v, %d)", label, form.Followed, form.FollowerCount, wantFollowed, wantCount)
		}
	}
	assertDetailFollow("follower", viewer, project.ID, item.ID, true, 2)
	assertDetailFollow("non-follower", admin, project.ID, item.ID, false, 2)
	assertDetailFollow("archived follower", viewer, otherProject.ID, archived.ID, true, 1)

	createForm, err := workitems.CreateRecordForm(ctx, workItemActorForAPITest(t, admin), project.ID, "delivery")
	must(t, err)
	if createForm.Followed != nil || createForm.FollowerCount != nil {
		t.Fatalf("create form unexpectedly exposed follow summary: %v %v", createForm.Followed, createForm.FollowerCount)
	}

	appCred := installViewFixtureApp(t, world, admin, project, "关注详情读取应用", "viewer", []string{"work_items:read"})
	appActor := issueViewFixtureApp(t, world, appCred, []string{"work_items:read"})
	appForm, err := workitems.RecordDetailForm(ctx, workItemActorForAPITest(t, appActor), project.ID, item.ID)
	must(t, err)
	if appForm.Followed != nil || appForm.FollowerCount != nil {
		t.Fatalf("application detail form exposed follow summary: %v %v", appForm.Followed, appForm.FollowerCount)
	}
	appRaw, err := json.Marshal(appForm)
	must(t, err)
	if strings.Contains(string(appRaw), `"followed"`) || strings.Contains(string(appRaw), `"followerCount"`) {
		t.Fatalf("application detail form JSON did not omit follow fields: %s", appRaw)
	}
	_, err = workitems.RecordFollowers(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, workitemfixture.RecordPageQuery{Cursor: "**bad**"})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	global, err := workitems.FollowedRecords(ctx, workItemActorForAPITest(t, viewer), workitemfixture.FollowedRecordQuery{RecordPageQuery: workitemfixture.RecordPageQuery{Limit: 1}})
	must(t, err)
	if len(global.Items) != 1 || global.NextCursor == "" {
		t.Fatalf("personal pagination did not include both projects: %+v", global)
	}
	next, err := workitems.FollowedRecords(ctx, workItemActorForAPITest(t, viewer), workitemfixture.FollowedRecordQuery{RecordPageQuery: workitemfixture.RecordPageQuery{
		Limit: 1, Cursor: global.NextCursor,
	}})
	must(t, err)
	if len(next.Items) != 1 || next.Items[0].RecordID == global.Items[0].RecordID || next.NextCursor != "" {
		t.Fatalf("personal cursor did not continue across projects: %+v", next)
	}
	archivedPage, err := workitems.FollowedRecords(ctx, workItemActorForAPITest(t, viewer), workitemfixture.FollowedRecordQuery{ProjectID: otherProject.ID})
	must(t, err)
	if len(archivedPage.Items) != 1 || archivedPage.Items[0].RecordID != archived.ID ||
		archivedPage.Items[0].ArchivedAt == nil || archivedPage.Items[0].ProjectName != otherProject.Name ||
		archivedPage.Items[0].SpaceID != otherProject.SpaceID || archivedPage.Items[0].StatusName == "" || archivedPage.Items[0].StatusCategory == "" ||
		archivedPage.Items[0].TypeName != "交付" || archivedPage.Items[0].FollowedAt.IsZero() {
		t.Fatalf("archived readable work item was excluded or lost metadata: %+v", archivedPage)
	}

	foreign := otherTenantAdmin(t, db)
	foreignFollows, err := workitems.FollowedRecords(ctx, workItemActorForAPITest(t, foreign), workitemfixture.FollowedRecordQuery{ProjectID: otherProject.ID})
	must(t, err)
	if len(foreignFollows.Items) != 0 || foreignFollows.NextCursor != "" {
		t.Fatalf("personal follows crossed the caller's tenant: %+v", foreignFollows)
	}
	installation, err := authz.NewInstallationSubject(viewer.TenantID, "unexpected-application", "unexpected-installation")
	must(t, err)
	delegated, err := authz.NewDelegatedSubject(installation, identityTestSubject(t, viewer))
	must(t, err)
	_, err = workitems.FollowedRecords(ctx, workitemmodel.Actor{Subject: delegated}, workitemfixture.FollowedRecordQuery{})
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = world.Identity.SetTenantMemberActive(ctx, identityTestSubject(t, admin), admin.RequestID, viewer.MemberID, false)
	must(t, err)
	_, err = workitems.FollowedRecords(ctx, workItemActorForAPITest(t, viewer), workitemfixture.FollowedRecordQuery{})
	requireDomainError(t, err, http.StatusForbidden, "tenant_membership_required")
	_, err = world.Identity.SetTenantMemberActive(ctx, identityTestSubject(t, admin), admin.RequestID, viewer.MemberID, true)
	must(t, err)
	resumed, err := workitems.FollowedRecords(ctx, workItemActorForAPITest(t, viewer), workitemfixture.FollowedRecordQuery{ProjectID: otherProject.ID})
	must(t, err)
	if len(resumed.Items) != 1 || resumed.Items[0].RecordID != archived.ID {
		t.Fatalf("resuming the member did not recover their visible follows: %+v", resumed)
	}

	definition.Types[0].Visibility = "participants"
	_, err = publishAPITestDefinition(ctx, world.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	_, err = workitems.RecordFollowers(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, workitemfixture.RecordPageQuery{})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	list, err = workitems.RecordFollowers(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemfixture.RecordPageQuery{})
	must(t, err)
	if len(list.Items) != 1 || list.Items[0].MemberID != editor.MemberID {
		t.Fatalf("dormant follower appeared in the live roster: %+v", list)
	}
	assertDetailFollow("non-follower after visibility shrink", admin, project.ID, item.ID, false, 1)
	assertDetailFollow("follower after visibility shrink", editor, project.ID, item.ID, true, 1)
	hidden, err := workitems.FollowedRecords(ctx, workItemActorForAPITest(t, viewer), workitemfixture.FollowedRecordQuery{ProjectID: project.ID})
	must(t, err)
	if len(hidden.Items) != 0 {
		t.Fatalf("hidden work item appeared in personal follows: %+v", hidden)
	}
	must(t, workitems.SetRecordFollower(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, viewer.MemberID, false))
	var dormantCount, adminUnfollowAudit int
	must(t, db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM record_followers
		WHERE (tenant_id,project_id,record_id,member_id)=($1,$2,$3::uuid,$4)), (SELECT count(*) FROM audit_events
		WHERE (tenant_id,project_id,resource_id,event_type,actor_member_id,details->>'memberId')=($1,$2,$3::uuid::text,'work_item.unfollowed',$5,$4))`,
		admin.TenantID, project.ID, item.ID, viewer.MemberID, admin.MemberID).Scan(&dormantCount, &adminUnfollowAudit))
	if dormantCount != 0 || adminUnfollowAudit != 1 {
		t.Fatalf("admin removal did not clear or attribute the dormant follow: remaining=%d audit=%d", dormantCount, adminUnfollowAudit)
	}
	must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), otherProject.ID, archived.ID, lifecycleFixtureRevision(t, world, admin, otherProject.ID, archived.ID)))
	requireDomainError(t, workitems.SetRecordFollower(ctx, workItemActorForAPITest(t, viewer), otherProject.ID, archived.ID, "", true),
		http.StatusNotFound, "record_not_found")
	remaining, err := workitems.FollowedRecords(ctx, workItemActorForAPITest(t, viewer), workitemfixture.FollowedRecordQuery{})
	must(t, err)
	if len(remaining.Items) != 0 {
		t.Fatalf("deleted work item appeared in personal follows: %+v", remaining)
	}
}

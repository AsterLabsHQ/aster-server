package server_test

import (
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/reviewfixture"
)

func TestMemberReviewIssueNotificationsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	notifications := repo.Notifications
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	assignee := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	follower := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	project, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: "Review issue inbox"})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, assignee.MemberID, "editor")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, follower.MemberID, "viewer")
	must(t, err)
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, notificationReviewIssueDefinition())
	must(t, err)
	createSource := func() workitemmodel.Record {
		t.Helper()
		source, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "Review source",
			RoleAssignments: map[string][]string{"pm": {admin.MemberID}}}, "")
		must(t, err)
		for _, recipient := range []testworld.Actor{assignee, follower} {
			must(t, repo.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, recipient), project.ID, source.ID, recipient.MemberID, true))
		}
		return source
	}
	raise := func(source workitemmodel.Record) (reviewfixture.RaisedRecordReviewIssue, error) {
		t.Helper()
		flow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), project.ID, source.ID)
		must(t, err)
		return repo.Reviews.RaiseRecordReviewIssue(ctx, reviewTestActor(t, admin), project.ID, source.ID, "review", reviewfixture.RaiseRecordReviewIssueInput{
			Revision: requireNodeState(t, flow, "review", "active").RaiseReviewIssueRevision, Attempt: 1, Title: "Resolve API error codes", AssigneeIDs: []string{assignee.MemberID},
		})
	}
	inbox := func(recipient testworld.Actor) notificationfixture.MemberNotificationPage {
		t.Helper()
		page, err := notifications.MemberNotifications(ctx, notificationSubject(recipient), notificationfixture.MemberNotificationQuery{ProjectID: project.ID, Kind: "review_issue"})
		must(t, err)
		return page
	}
	source := createSource()
	raised, err := raise(source)
	must(t, err)
	for _, recipient := range []testworld.Actor{assignee, follower} {
		page := inbox(recipient)
		if page.UnreadCount != 1 || len(page.Items) != 1 {
			t.Fatalf("expected one de-duplicated notification for %s, got %+v", recipient.MemberID, page)
		}
		item := page.Items[0]
		if item.EventType != "work_item.review_issue_raised" || item.RecordID != raised.Issue.RecordID ||
			item.Content == nil || item.Content.Link == nil || item.Content.Link.WorkItemID != raised.Issue.RecordID ||
			item.Content.WorkItem == nil || item.Content.WorkItem.Title != "Resolve API error codes" ||
			item.TriggerActor == nil || item.TriggerActor.ID != admin.MemberID || item.Actionable {
			t.Fatalf("notification must link only to the issue and identify its author: %+v", item)
		}
	}
	oldFollowerNotice := inbox(follower).Items[0]
	_, err = editViewFixtureDefinition(t, ctx, repo, admin, project.ID, func(definition *configmodel.ProjectDefinition) {
		definition.Types[2].Visibility = "participants"
	})
	must(t, err)
	if page := inbox(follower); len(page.Items) != 0 || page.UnreadCount != 0 {
		t.Fatalf("inbox exposed a now-private issue: %+v", page)
	}
	_, err = notifications.MarkMemberNotificationRead(ctx, notificationSubject(follower), oldFollowerNotice.ID, oldFollowerNotice.MergeCount)
	requireDomainError(t, err, http.StatusNotFound, "member_notification_not_found")
	assigneeNotice := inbox(assignee).Items[0]
	item, err := notifications.MarkMemberNotificationRead(ctx, notificationSubject(assignee), assigneeNotice.ID, assigneeNotice.MergeCount)
	must(t, err)
	if item.ReadAt == nil || inbox(assignee).UnreadCount != 0 {
		t.Fatal("visible review notice could not be marked read")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_review_issue_notifications
		ADD CONSTRAINT reject_review_issue_notice CHECK (kind <> 'review_issue') NOT VALID`)
	must(t, err)
	failedSource := createSource()
	if _, err := raise(failedSource); err == nil {
		t.Fatal("issue creation succeeded without its notification receipt")
	}
	var receipts, records, links, events int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM record_review_issues WHERE (tenant_id,project_id,source_record_id)=($1,$2,$3)),
		(SELECT count(*) FROM records WHERE (tenant_id,project_id,type_id)=($1,$2,'issue')),
		(SELECT count(*) FROM record_links WHERE (tenant_id,project_id,source_id,relation_id)=($1,$2,$3,'tracks')),
		(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id,event_type)=($1,$2,'work_item.review_issue_raised'))`,
		admin.TenantID, project.ID, failedSource.ID).Scan(&receipts, &records, &links, &events))
	if receipts != 0 || records != 1 || links != 0 || events != 1 || len(inbox(assignee).Items) != 1 {
		t.Fatalf("failed notification left an issue, link, or event: %d, %d, %d, %d", receipts, records, links, events)
	}
}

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
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestMemberNotificationFiltersAndProjectMarkRead(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	notifications := repo.Notifications
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	recipient := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "通知筛选")
	must(t, err)
	release := publishViewFixtureTemplate(t, repo, owner, space.ID, configmodel.ProjectDefinition{
		Revision: 1, Types: []configmodel.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付事项"}},
	})
	createFollowedItem := func(name string) (string, string) {
		t.Helper()
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID,
		}, release)
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, recipient.MemberID, "viewer")
		must(t, err)
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "delivery", Title: name,
		}, "")
		must(t, err)
		must(t, repo.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, recipient), project.ID, item.ID, "", true))
		_, err = repo.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, workitemfixture.CreateRecordCommentInput{Body: "需要核对"}, "")
		must(t, err)
		return project.ID, item.ID
	}
	firstProject, firstItem := createFollowedItem("一期")
	secondProject, _ := createFollowedItem("二期")
	_, err = repo.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, owner), firstProject, firstItem, workitemfixture.CreateRecordCommentInput{
		Body: "请你核对", MentionMemberIDs: []string{recipient.MemberID},
	}, "")
	must(t, err)

	assertUnread := func(projectID, kind string, expected int64) {
		t.Helper()
		count, err := notifications.CountUnreadMemberNotifications(ctx, notificationSubject(recipient), projectID, kind)
		must(t, err)
		if count != expected {
			t.Fatalf("unexpected unread count for project %q, kind %q: got %d, want %d", projectID, kind, count, expected)
		}
	}
	assertUnread("", "", 3)
	assertUnread(firstProject, "", 2)
	assertUnread(firstProject, "comment_mention", 1)
	assertUnread(secondProject, "comment_mention", 0)
	assertUnread("", "followed_work_item", 2)

	query := notificationfixture.MemberNotificationQuery{ProjectID: firstProject, UnreadOnly: true, Limit: 1}
	page, err := notifications.MemberNotifications(ctx, notificationSubject(recipient), query)
	must(t, err)
	if len(page.Items) != 1 || page.UnreadCount != 2 || page.NextCursor == "" || page.Items[0].Kind != "comment_mention" {
		t.Fatalf("project filter or pagination returned an unexpected page: %+v", page)
	}
	notice := page.Items[0]
	if notice.TriggerActor == nil || notice.TriggerActor.Kind != "member" || notice.TriggerActor.ID != owner.MemberID ||
		notice.SourceRule != nil || notice.MergeCount != 1 || !notice.CreatedAt.Equal(notice.LatestAt) {
		t.Fatalf("comment source metadata is incorrect: %+v", notice)
	}
	query.Cursor = page.NextCursor
	next, err := notifications.MemberNotifications(ctx, notificationSubject(recipient), query)
	must(t, err)
	if len(next.Items) != 1 || next.Items[0].Kind != "followed_work_item" || next.UnreadCount != 2 || next.NextCursor != "" {
		t.Fatalf("second page did not keep project scope: %+v", next)
	}
	query.Kind = "followed_work_item"
	_, err = notifications.MemberNotifications(ctx, notificationSubject(recipient), query)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	all, err := notifications.MemberNotifications(ctx, notificationSubject(recipient), notificationfixture.MemberNotificationQuery{UnreadOnly: true})
	must(t, err)
	marked, err := notifications.MarkMemberNotificationsRead(ctx, notificationSubject(recipient), firstProject, notificationReadSnapshots(all.Items...))
	must(t, err)
	if marked != 2 {
		t.Fatalf("expected two notices marked in one project, got %d", marked)
	}
	assertUnread(firstProject, "", 0)
	assertUnread(secondProject, "", 1)
	assertUnread("", "", 1)
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, owner), secondProject, recipient.MemberID))
	assertUnread("", "", 0)
}

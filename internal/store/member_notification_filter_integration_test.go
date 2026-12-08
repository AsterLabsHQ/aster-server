package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/notificationfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestMemberNotificationFiltersAndProjectMarkRead(t *testing.T) {
	ctx := t.Context()
	repo, notifications := store.NewTestNotificationStore(t, openProjectModelTestDB(t, ctx))
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	recipient := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "通知筛选")
	must(t, err)
	release := publishDefinitionFixture(t, repo, owner, space.ID, store.ProjectDefinition{
		Revision: 1, Types: []store.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付事项"}},
	})
	createFollowedItem := func(name string) (string, string) {
		t.Helper()
		project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{
			Name: name, SpaceID: space.ID,
		}, release.Revision)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, recipient.MemberID, "viewer")
		must(t, err)
		item, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{
			TypeID: "delivery", Title: name,
		}, "")
		must(t, err)
		must(t, workItemServiceForTest(repo).SetRecordFollower(ctx, workItemActorForTest(recipient), project.ID, item.ID, "", true))
		_, err = workItemServiceForTest(repo).CreateRecordComment(ctx, workItemActorForTest(owner), project.ID, item.ID, workitemfixture.CreateRecordCommentInput{Body: "需要核对"}, "")
		must(t, err)
		return project.ID, item.ID
	}
	firstProject, firstItem := createFollowedItem("一期")
	secondProject, _ := createFollowedItem("二期")
	_, err = workItemServiceForTest(repo).CreateRecordComment(ctx, workItemActorForTest(owner), firstProject, firstItem, workitemfixture.CreateRecordCommentInput{
		Body: "请你核对", MentionMemberIDs: []string{recipient.MemberID},
	}, "")
	must(t, err)

	assertUnread := func(projectID, kind string, expected int64) {
		t.Helper()
		count, err := notifications.CountUnreadMemberNotifications(ctx, openPlatformSubject(recipient), projectID, kind)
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
	page, err := notifications.MemberNotifications(ctx, openPlatformSubject(recipient), query)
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
	next, err := notifications.MemberNotifications(ctx, openPlatformSubject(recipient), query)
	must(t, err)
	if len(next.Items) != 1 || next.Items[0].Kind != "followed_work_item" || next.UnreadCount != 2 || next.NextCursor != "" {
		t.Fatalf("second page did not keep project scope: %+v", next)
	}
	query.Kind = "followed_work_item"
	_, err = notifications.MemberNotifications(ctx, openPlatformSubject(recipient), query)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	marked, err := notifications.MarkAllMemberNotificationsRead(ctx, openPlatformSubject(recipient), firstProject)
	must(t, err)
	if marked != 2 {
		t.Fatalf("expected two notices marked in one project, got %d", marked)
	}
	assertUnread(firstProject, "", 0)
	assertUnread(secondProject, "", 1)
	assertUnread("", "", 1)
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(owner), secondProject, recipient.MemberID))
	assertUnread("", "", 0)
}

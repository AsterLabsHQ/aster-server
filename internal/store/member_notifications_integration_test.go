package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/notificationfixture"
)

func TestSpaceAccessMemberNotificationsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo, notifications := store.NewTestNotificationStore(t, db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	initialReviewer := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	laterReviewer := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	applicant := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	foreign := permissionGroupFixture(t, db, repo, owner)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "空间通知验收")
	must(t, err)
	for _, reviewer := range []store.Principal{initialReviewer, laterReviewer} {
		_, err := definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, reviewer.MemberID, "member")
		must(t, err)
	}
	policy, err := definitionServiceForTest(repo).ReplaceSpaceAccessPolicy(ctx, definitionActorForTest(owner), space.ID, definitionfixture.ReplaceSpaceAccessPolicyInput{
		ExpectedRevision: 1, ApproverMemberIDs: []string{owner.MemberID, initialReviewer.MemberID},
	})
	must(t, err)
	list := func(actor store.Principal, query notificationfixture.MemberNotificationQuery) notificationfixture.MemberNotificationPage {
		t.Helper()
		page, err := notifications.MemberNotifications(ctx, openPlatformSubject(actor), query)
		must(t, err)
		return page
	}
	expectEmpty := func(actor store.Principal) {
		t.Helper()
		page := list(actor, notificationfixture.MemberNotificationQuery{})
		if len(page.Items) != 0 || page.UnreadCount != 0 || page.Items == nil {
			t.Fatalf("empty inbox disclosed another recipient or returned a null list: %+v", page)
		}
	}
	assertNotification := func(item notificationfixture.MemberNotification, requestID, kind, status string, actionable bool) {
		t.Helper()
		if item.ID == "" || item.SpaceID != space.ID || item.RequestID != requestID || item.Kind != kind ||
			item.Status != status || item.Actionable != actionable || item.CreatedAt.IsZero() {
			t.Fatalf("incorrect notification or live request state: %+v", item)
		}
	}
	requestInput := definitionfixture.SubmitSpaceAccessRequestInput{Reason: "member-inbox-private-reason"}
	first, err := definitionServiceForTest(repo).SubmitSpaceAccessRequest(ctx, definitionActorForTest(applicant), space.ID, "first-notification-key", requestInput)
	must(t, err)
	repeat, err := definitionServiceForTest(repo).SubmitSpaceAccessRequest(ctx, definitionActorForTest(applicant), space.ID, "first-notification-key", requestInput)
	must(t, err)
	if repeat.ID != first.ID {
		t.Fatal("replayed submission created a different request")
	}
	firstPage := list(owner, notificationfixture.MemberNotificationQuery{})
	if len(firstPage.Items) != 1 || firstPage.UnreadCount != 1 {
		t.Fatalf("replayed submission duplicated reviewer alerts: %+v", firstPage)
	}
	assertNotification(firstPage.Items[0], first.ID, "space_access_review", "pending", true)
	linked, err := definitionServiceForTest(repo).SpaceAccessRequestDetail(ctx, definitionActorForTest(owner), space.ID, firstPage.Items[0].RequestID)
	must(t, err)
	if linked.ID != first.ID || linked.Reason != requestInput.Reason {
		t.Fatalf("review notification did not open its source request: %+v", linked)
	}
	for _, actor := range []store.Principal{foreign, laterReviewer} {
		_, err := definitionServiceForTest(repo).SpaceAccessRequestDetail(ctx, definitionActorForTest(actor), space.ID, linked.ID)
		requireDomainError(t, err, http.StatusNotFound, "space_access_request_not_found")
	}
	if !firstPage.Items[0].CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("notification creation time differs from its submitted request: %+v", firstPage.Items[0])
	}
	expectEmpty(applicant)
	expectEmpty(laterReviewer)
	expectEmpty(foreign)
	app := store.Principal{TenantID: owner.TenantID, AppID: "outside-inbox"}
	_, err = notifications.MemberNotifications(ctx, openPlatformSubject(app), notificationfixture.MemberNotificationQuery{})
	requireStatus(t, err, http.StatusForbidden)
	_, err = notifications.MarkAllMemberNotificationsRead(ctx, openPlatformSubject(app), "")
	requireStatus(t, err, http.StatusForbidden)
	mixed := app
	mixed.MemberID = owner.MemberID
	_, err = notifications.CountUnreadMemberNotifications(ctx, openPlatformSubject(mixed), "", "")
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = notifications.MarkMemberNotificationRead(ctx, openPlatformSubject(mixed), firstPage.Items[0].ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = notifications.MemberMetricDigest(ctx, openPlatformSubject(mixed), firstPage.Items[0].ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	second, err := definitionServiceForTest(repo).SubmitSpaceAccessRequest(ctx, definitionActorForTest(applicant), space.ID, "replacement-notification-key",
		definitionfixture.SubmitSpaceAccessRequestInput{Reason: "updated-private-reason", ReplacesRequestID: first.ID})
	must(t, err)
	ownerFirst := list(owner, notificationfixture.MemberNotificationQuery{Limit: 1, UnreadOnly: true})
	if len(ownerFirst.Items) != 1 || ownerFirst.UnreadCount != 2 || ownerFirst.NextCursor == "" {
		t.Fatalf("unread count or continuation only considered the first page: %+v", ownerFirst)
	}
	assertNotification(ownerFirst.Items[0], second.ID, "space_access_review", "pending", true)
	ownerNext := list(owner, notificationfixture.MemberNotificationQuery{Limit: 1, UnreadOnly: true, Cursor: ownerFirst.NextCursor})
	if len(ownerNext.Items) != 1 || ownerNext.UnreadCount != 2 || ownerNext.NextCursor != "" {
		t.Fatalf("unread continuation repeated or omitted notifications: %+v", ownerNext)
	}
	assertNotification(ownerNext.Items[0], first.ID, "space_access_review", "superseded", false)
	_, err = notifications.MemberNotifications(ctx, openPlatformSubject(initialReviewer), notificationfixture.MemberNotificationQuery{Limit: 1, UnreadOnly: true, Cursor: ownerFirst.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = notifications.MemberNotifications(ctx, openPlatformSubject(owner), notificationfixture.MemberNotificationQuery{Limit: 1, Cursor: ownerFirst.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = notifications.MarkMemberNotificationRead(ctx, openPlatformSubject(applicant), ownerFirst.Items[0].ID)
	requireDomainError(t, err, http.StatusNotFound, "member_notification_not_found")
	_, err = notifications.MarkMemberNotificationRead(ctx, openPlatformSubject(foreign), ownerFirst.Items[0].ID)
	requireDomainError(t, err, http.StatusNotFound, "member_notification_not_found")

	marked, err := notifications.MarkMemberNotificationRead(ctx, openPlatformSubject(owner), ownerFirst.Items[0].ID)
	must(t, err)
	markedAgain, err := notifications.MarkMemberNotificationRead(ctx, openPlatformSubject(owner), ownerFirst.Items[0].ID)
	must(t, err)
	if marked.ReadAt == nil || markedAgain.ReadAt == nil || !marked.ReadAt.Equal(*markedAgain.ReadAt) {
		t.Fatalf("reading the same item changed its receipt: %+v %+v", marked, markedAgain)
	}
	if unseen := list(owner, notificationfixture.MemberNotificationQuery{UnreadOnly: true}); len(unseen.Items) != 1 ||
		unseen.Items[0].RequestID != first.ID || unseen.UnreadCount != 1 {
		t.Fatalf("individually read item still contributes to unread inbox: %+v", unseen)
	}

	initialPage := list(initialReviewer, notificationfixture.MemberNotificationQuery{Limit: 1})
	if len(initialPage.Items) != 1 || initialPage.UnreadCount != 2 || initialPage.NextCursor == "" {
		t.Fatalf("original reviewer did not receive both notifications: %+v", initialPage)
	}
	policy, err = definitionServiceForTest(repo).ReplaceSpaceAccessPolicy(ctx, definitionActorForTest(owner), space.ID, definitionfixture.ReplaceSpaceAccessPolicyInput{
		ExpectedRevision: policy.Revision, ApproverMemberIDs: []string{owner.MemberID, laterReviewer.MemberID},
	})
	must(t, err)
	expectEmpty(initialReviewer)
	expectEmpty(laterReviewer)
	if tail := list(initialReviewer, notificationfixture.MemberNotificationQuery{Cursor: initialPage.NextCursor}); len(tail.Items) != 0 || tail.UnreadCount != 0 {
		t.Fatalf("revoked reviewer cursor still exposed history: %+v", tail)
	}
	_, err = notifications.MarkMemberNotificationRead(ctx, openPlatformSubject(initialReviewer), initialPage.Items[0].ID)
	requireDomainError(t, err, http.StatusNotFound, "member_notification_not_found")
	_, err = definitionServiceForTest(repo).SpaceAccessRequestDetail(ctx, definitionActorForTest(initialReviewer), space.ID, initialPage.Items[0].RequestID)
	requireDomainError(t, err, http.StatusNotFound, "space_access_request_not_found")
	changed, err := notifications.MarkAllMemberNotificationsRead(ctx, openPlatformSubject(initialReviewer), "")
	must(t, err)
	if changed != 0 {
		t.Fatalf("bulk read changed revoked notifications: %d", changed)
	}
	changed, err = notifications.MarkAllMemberNotificationsRead(ctx, openPlatformSubject(owner), "")
	must(t, err)
	if changed != 1 {
		t.Fatalf("bulk read touched more than the remaining unread item: %d", changed)
	}
	changed, err = notifications.MarkAllMemberNotificationsRead(ctx, openPlatformSubject(owner), "")
	must(t, err)
	if changed != 0 {
		t.Fatalf("repeat bulk read reported changes: %d", changed)
	}

	_, err = db.ExecContext(ctx, `ALTER TABLE member_notifications ADD CONSTRAINT reject_test_access_result CHECK
		(kind <> 'space_access_result') NOT VALID`)
	must(t, err)
	approve := definitionfixture.DecideSpaceAccessRequestInput{Decision: "approve"}
	if _, err := definitionServiceForTest(repo).DecideSpaceAccessRequest(ctx, definitionActorForTest(laterReviewer), space.ID, second.ID, approve); err == nil {
		t.Fatal("approval succeeded after its member notification insert failed")
	}
	_, err = definitionServiceForTest(repo).SpaceMembers(ctx, definitionActorForTest(applicant), space.ID)
	requireStatus(t, err, http.StatusNotFound)
	queue, err := definitionServiceForTest(repo).SpaceAccessRequests(ctx, definitionActorForTest(laterReviewer), space.ID, definitionfixture.SpaceAccessRequestQuery{View: "review"})
	must(t, err)
	if len(queue.Items) != 1 || queue.Items[0].ID != second.ID {
		t.Fatalf("failed notification insert committed the decision: %+v", queue)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_notifications DROP CONSTRAINT reject_test_access_result`)
	must(t, err)
	decided, err := definitionServiceForTest(repo).DecideSpaceAccessRequest(ctx, definitionActorForTest(laterReviewer), space.ID, second.ID, approve)
	must(t, err)
	_, err = definitionServiceForTest(repo).DecideSpaceAccessRequest(ctx, definitionActorForTest(laterReviewer), space.ID, second.ID, approve)
	must(t, err)
	result := list(applicant, notificationfixture.MemberNotificationQuery{UnreadOnly: true})
	if len(result.Items) != 1 || result.UnreadCount != 1 || decided.DecidedAt == nil || !result.Items[0].CreatedAt.Equal(*decided.DecidedAt) {
		t.Fatalf("approval replay duplicated or misdated applicant notification: %+v", result)
	}
	assertNotification(result.Items[0], second.ID, "space_access_result", "approved", false)
	serialized, err := json.Marshal(result)
	must(t, err)
	for _, private := range []string{"member-inbox-private-reason", "updated-private-reason", "first-notification-key", "decidedByMemberId", "applicantMemberId", "recipientMemberId"} {
		if strings.Contains(string(serialized), private) {
			t.Fatalf("member notice exposes private application data: %s", serialized)
		}
	}
	must(t, definitionServiceForTest(repo).RemoveSpaceMember(ctx, definitionActorForTest(owner), space.ID, applicant.MemberID))
	afterRemoval := list(applicant, notificationfixture.MemberNotificationQuery{})
	if len(afterRemoval.Items) != 1 || afterRemoval.Items[0].ID != result.Items[0].ID {
		t.Fatalf("loss of space membership erased the applicant's own receipt: %+v", afterRemoval)
	}
	linked, err = definitionServiceForTest(repo).SpaceAccessRequestDetail(ctx, definitionActorForTest(applicant), space.ID, afterRemoval.Items[0].RequestID)
	must(t, err)
	if linked.ID != second.ID || linked.Status != "approved" {
		t.Fatalf("applicant could not open their result after leaving: %+v", linked)
	}
	current := list(owner, notificationfixture.MemberNotificationQuery{})
	approvedIndex := slices.IndexFunc(current.Items, func(item notificationfixture.MemberNotification) bool { return item.RequestID == second.ID })
	if approvedIndex < 0 || current.UnreadCount != 0 {
		t.Fatalf("terminal status changed to unread or erased an active reviewer's history: %+v", current)
	}
	assertNotification(current.Items[approvedIndex], second.ID, "space_access_review", "approved", false)

	_, err = definitionServiceForTest(repo).ReplaceSpaceAccessPolicy(ctx, definitionActorForTest(owner), space.ID, definitionfixture.ReplaceSpaceAccessPolicyInput{
		ExpectedRevision: policy.Revision, ApproverMemberIDs: []string{owner.MemberID, initialReviewer.MemberID},
	})
	must(t, err)
	if reauthorized := list(initialReviewer, notificationfixture.MemberNotificationQuery{}); len(reauthorized.Items) != 2 || reauthorized.UnreadCount != 2 {
		t.Fatalf("hidden items were modified by marking all while revoked: %+v", reauthorized)
	}
	rejected, err := definitionServiceForTest(repo).SubmitSpaceAccessRequest(ctx, definitionActorForTest(applicant), space.ID, "rejected-notification-key", requestInput)
	must(t, err)
	_, err = definitionServiceForTest(repo).DecideSpaceAccessRequest(ctx, definitionActorForTest(owner), space.ID, rejected.ID, definitionfixture.DecideSpaceAccessRequestInput{Decision: "reject"})
	must(t, err)
	denied := list(applicant, notificationfixture.MemberNotificationQuery{})
	if len(denied.Items) != 2 || denied.UnreadCount != 2 {
		t.Fatalf("rejected applicant lost their result outside the space: %+v", denied)
	}
	assertNotification(denied.Items[0], rejected.ID, "space_access_result", "rejected", false)
}

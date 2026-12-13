package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestSpaceAccessMemberNotificationsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	notifications := repo.Notifications
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	initialReviewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	laterReviewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	applicant := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	foreign := otherTenantAdmin(t, db)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "空间通知验收")
	must(t, err)
	for _, reviewer := range []testworld.Actor{initialReviewer, laterReviewer} {
		_, err := repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), space.ID, reviewer.MemberID, "member")
		must(t, err)
	}
	policy, err := repo.Definition.ReplaceSpaceAccessPolicy(ctx, definitionActorForAPITest(t, owner), space.ID, definitionfixture.ReplaceSpaceAccessPolicyInput{
		ExpectedRevision: 1, ApproverMemberIDs: []string{owner.MemberID, initialReviewer.MemberID},
	})
	must(t, err)
	list := func(actor testworld.Actor, query notificationfixture.MemberNotificationQuery) notificationfixture.MemberNotificationPage {
		t.Helper()
		page, err := notifications.MemberNotifications(ctx, notificationSubject(actor), query)
		must(t, err)
		return page
	}
	expectEmpty := func(actor testworld.Actor) {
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
	first, err := repo.Definition.SubmitSpaceAccessRequest(ctx, definitionActorForAPITest(t, applicant), space.ID, "first-notification-key", requestInput)
	must(t, err)
	repeat, err := repo.Definition.SubmitSpaceAccessRequest(ctx, definitionActorForAPITest(t, applicant), space.ID, "first-notification-key", requestInput)
	must(t, err)
	if repeat.ID != first.ID {
		t.Fatal("replayed submission created a different request")
	}
	firstPage := list(owner, notificationfixture.MemberNotificationQuery{})
	if len(firstPage.Items) != 1 || firstPage.UnreadCount != 1 {
		t.Fatalf("replayed submission duplicated reviewer alerts: %+v", firstPage)
	}
	assertNotification(firstPage.Items[0], first.ID, "space_access_review", "pending", true)
	linked, err := repo.Definition.SpaceAccessRequestDetail(ctx, definitionActorForAPITest(t, owner), space.ID, firstPage.Items[0].RequestID)
	must(t, err)
	if linked.ID != first.ID || linked.Reason != requestInput.Reason {
		t.Fatalf("review notification did not open its source request: %+v", linked)
	}
	for _, actor := range []testworld.Actor{foreign, laterReviewer} {
		_, err := repo.Definition.SpaceAccessRequestDetail(ctx, definitionActorForAPITest(t, actor), space.ID, linked.ID)
		requireDomainError(t, err, http.StatusNotFound, "space_access_request_not_found")
	}
	if !firstPage.Items[0].CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("notification creation time differs from its submitted request: %+v", firstPage.Items[0])
	}
	expectEmpty(applicant)
	expectEmpty(laterReviewer)
	expectEmpty(foreign)
	app := testworld.Actor{TenantID: owner.TenantID, AppID: "outside-inbox"}
	_, err = notifications.MemberNotifications(ctx, notificationSubject(app), notificationfixture.MemberNotificationQuery{})
	requireViewStatus(t, err, http.StatusForbidden)
	_, err = notifications.MarkMemberNotificationsRead(ctx, notificationSubject(app), "", nil)
	requireViewStatus(t, err, http.StatusForbidden)
	mixed := app
	mixed.MemberID = owner.MemberID
	_, err = notifications.CountUnreadMemberNotifications(ctx, notificationSubject(mixed), "", "")
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = notifications.MarkMemberNotificationRead(ctx, notificationSubject(mixed), firstPage.Items[0].ID, firstPage.Items[0].MergeCount)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = notifications.MemberMetricDigest(ctx, notificationSubject(mixed), firstPage.Items[0].ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	second, err := repo.Definition.SubmitSpaceAccessRequest(ctx, definitionActorForAPITest(t, applicant), space.ID, "replacement-notification-key",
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
	_, err = notifications.MemberNotifications(ctx, notificationSubject(initialReviewer), notificationfixture.MemberNotificationQuery{Limit: 1, UnreadOnly: true, Cursor: ownerFirst.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = notifications.MemberNotifications(ctx, notificationSubject(owner), notificationfixture.MemberNotificationQuery{Limit: 1, Cursor: ownerFirst.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = notifications.MarkMemberNotificationRead(ctx, notificationSubject(applicant), ownerFirst.Items[0].ID, ownerFirst.Items[0].MergeCount)
	requireDomainError(t, err, http.StatusNotFound, "member_notification_not_found")
	_, err = notifications.MarkMemberNotificationRead(ctx, notificationSubject(foreign), ownerFirst.Items[0].ID, ownerFirst.Items[0].MergeCount)
	requireDomainError(t, err, http.StatusNotFound, "member_notification_not_found")

	marked, err := notifications.MarkMemberNotificationRead(ctx, notificationSubject(owner), ownerFirst.Items[0].ID, ownerFirst.Items[0].MergeCount)
	must(t, err)
	markedAgain, err := notifications.MarkMemberNotificationRead(ctx, notificationSubject(owner), ownerFirst.Items[0].ID, ownerFirst.Items[0].MergeCount)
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
	policy, err = repo.Definition.ReplaceSpaceAccessPolicy(ctx, definitionActorForAPITest(t, owner), space.ID, definitionfixture.ReplaceSpaceAccessPolicyInput{
		ExpectedRevision: policy.Revision, ApproverMemberIDs: []string{owner.MemberID, laterReviewer.MemberID},
	})
	must(t, err)
	expectEmpty(initialReviewer)
	expectEmpty(laterReviewer)
	if tail := list(initialReviewer, notificationfixture.MemberNotificationQuery{Cursor: initialPage.NextCursor}); len(tail.Items) != 0 || tail.UnreadCount != 0 {
		t.Fatalf("revoked reviewer cursor still exposed history: %+v", tail)
	}
	_, err = notifications.MarkMemberNotificationRead(ctx, notificationSubject(initialReviewer), initialPage.Items[0].ID, initialPage.Items[0].MergeCount)
	requireDomainError(t, err, http.StatusNotFound, "member_notification_not_found")
	_, err = repo.Definition.SpaceAccessRequestDetail(ctx, definitionActorForAPITest(t, initialReviewer), space.ID, initialPage.Items[0].RequestID)
	requireDomainError(t, err, http.StatusNotFound, "space_access_request_not_found")
	changed, err := notifications.MarkMemberNotificationsRead(ctx, notificationSubject(initialReviewer), "", notificationReadSnapshots(initialPage.Items...))
	must(t, err)
	if changed != 0 {
		t.Fatalf("bulk read changed revoked notifications: %d", changed)
	}
	ownerSnapshots := notificationReadSnapshots(ownerFirst.Items[0], ownerNext.Items[0])
	changed, err = notifications.MarkMemberNotificationsRead(ctx, notificationSubject(owner), "", ownerSnapshots)
	must(t, err)
	if changed != 1 {
		t.Fatalf("bulk read touched more than the remaining unread item: %d", changed)
	}
	changed, err = notifications.MarkMemberNotificationsRead(ctx, notificationSubject(owner), "", ownerSnapshots)
	must(t, err)
	if changed != 0 {
		t.Fatalf("repeat bulk read reported changes: %d", changed)
	}

	_, err = db.ExecContext(ctx, `ALTER TABLE member_notifications ADD CONSTRAINT reject_test_access_result CHECK
		(kind <> 'space_access_result') NOT VALID`)
	must(t, err)
	approve := definitionfixture.DecideSpaceAccessRequestInput{Decision: "approve"}
	if _, err := repo.Definition.DecideSpaceAccessRequest(ctx, definitionActorForAPITest(t, laterReviewer), space.ID, second.ID, approve); err == nil {
		t.Fatal("approval succeeded after its member notification insert failed")
	}
	_, err = repo.Definition.SpaceMembers(ctx, definitionActorForAPITest(t, applicant), space.ID)
	requireViewStatus(t, err, http.StatusNotFound)
	queue, err := repo.Definition.SpaceAccessRequests(ctx, definitionActorForAPITest(t, laterReviewer), space.ID, definitionfixture.SpaceAccessRequestQuery{View: "review"})
	must(t, err)
	if len(queue.Items) != 1 || queue.Items[0].ID != second.ID {
		t.Fatalf("failed notification insert committed the decision: %+v", queue)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_notifications DROP CONSTRAINT reject_test_access_result`)
	must(t, err)
	decided, err := repo.Definition.DecideSpaceAccessRequest(ctx, definitionActorForAPITest(t, laterReviewer), space.ID, second.ID, approve)
	must(t, err)
	_, err = repo.Definition.DecideSpaceAccessRequest(ctx, definitionActorForAPITest(t, laterReviewer), space.ID, second.ID, approve)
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
	must(t, repo.Definition.RemoveSpaceMember(ctx, definitionActorForAPITest(t, owner), space.ID, applicant.MemberID))
	afterRemoval := list(applicant, notificationfixture.MemberNotificationQuery{})
	if len(afterRemoval.Items) != 1 || afterRemoval.Items[0].ID != result.Items[0].ID {
		t.Fatalf("loss of space membership erased the applicant's own receipt: %+v", afterRemoval)
	}
	linked, err = repo.Definition.SpaceAccessRequestDetail(ctx, definitionActorForAPITest(t, applicant), space.ID, afterRemoval.Items[0].RequestID)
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

	_, err = repo.Definition.ReplaceSpaceAccessPolicy(ctx, definitionActorForAPITest(t, owner), space.ID, definitionfixture.ReplaceSpaceAccessPolicyInput{
		ExpectedRevision: policy.Revision, ApproverMemberIDs: []string{owner.MemberID, initialReviewer.MemberID},
	})
	must(t, err)
	if reauthorized := list(initialReviewer, notificationfixture.MemberNotificationQuery{}); len(reauthorized.Items) != 2 || reauthorized.UnreadCount != 2 {
		t.Fatalf("hidden items were modified by marking all while revoked: %+v", reauthorized)
	}
	rejected, err := repo.Definition.SubmitSpaceAccessRequest(ctx, definitionActorForAPITest(t, applicant), space.ID, "rejected-notification-key", requestInput)
	must(t, err)
	_, err = repo.Definition.DecideSpaceAccessRequest(ctx, definitionActorForAPITest(t, owner), space.ID, rejected.ID, definitionfixture.DecideSpaceAccessRequestInput{Decision: "reject"})
	must(t, err)
	denied := list(applicant, notificationfixture.MemberNotificationQuery{})
	if len(denied.Items) != 2 || denied.UnreadCount != 2 {
		t.Fatalf("rejected applicant lost their result outside the space: %+v", denied)
	}
	assertNotification(denied.Items[0], rejected.ID, "space_access_result", "rejected", false)
}

package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/notificationfixture"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestProjectRecycleIndirectAccessOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo, notifications := store.NewTestNotificationStore(t, db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	store.AttachCrossSpaceForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	source := createLinkTestProject(t, repo, admin, "Active anchor project")
	target := createLinkTestProject(t, repo, admin, "Recyclable peer project")
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), target.ID, editor.MemberID, "editor")
	must(t, err)
	installation := installStatusAutomationApp(t, repo, admin, target)
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), target.ID, "notify-peer", store.AutomationRuleInput{
		Name: "Notify peer assignees", InstallationID: installation.Installation.ID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"},
		Action: store.AutomationAction{Kind: "send_notification", Recipients: []store.AutomationNotificationRecipient{{Kind: "record_assignees"}},
			NotificationTemplate: &store.NotificationTemplate{Title: "Review peer work"}},
	})
	must(t, err)
	anchor, err := createRecordForTest(repo, ctx, admin, source.ID, store.CreateRecordInput{
		Title: "Anchor", TypeID: "bug", WorkflowID: "regular",
	}, "")
	must(t, err)
	peer, err := createRecordForTest(repo, ctx, editor, target.ID, store.CreateRecordInput{
		Title: "Peer", TypeID: "bug", WorkflowID: "regular", AssigneeIDs: []string{admin.MemberID},
	}, "")
	must(t, err)
	drainAutomation(t, ctx, repo)
	inbox, err := notifications.MemberNotifications(ctx, openPlatformSubject(admin), notificationfixture.MemberNotificationQuery{})
	must(t, err)
	if len(inbox.Items) != 1 || inbox.UnreadCount != 1 || inbox.Items[0].RecordID != peer.ID {
		t.Fatalf("expected an unread notice for the peer: %+v", inbox)
	}
	notificationID := inbox.Items[0].ID
	date := "2026-12-07"
	_, err = store.PlanningForTest(repo).CreateWorkTimeEntry(ctx, admin, target.ID, peer.ID, planningfixture.CreateWorkTimeEntryInput{
		WorkDate: date, Minutes: 25,
	}, "project-recycle-indirect-work-time")
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "Peers", ReverseName: "Anchors",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug"},
	})
	must(t, err)
	_, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	candidateQuery := store.CrossSpaceCandidateQueryInput{RelationID: relation.ID}
	candidates, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(admin), source.ID, anchor.ID, candidateQuery)
	must(t, err)
	if len(candidates.Items) != 1 || candidates.Items[0].ID != peer.ID {
		t.Fatalf("peer fixture was not linkable: %+v", candidates)
	}
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(admin), source.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: peer.ID,
	})
	must(t, err)

	assertVisible := func(visible bool) {
		t.Helper()
		work, err := readWorkItemMyWork(repo, ctx, admin, store.MyWorkQuery{Limit: 100})
		must(t, err)
		if found := slices.ContainsFunc(work.Items, func(item store.MyWorkItem) bool {
			return item.Project.ID == target.ID && item.Record.ID == peer.ID
		}); found != visible {
			t.Fatalf("unexpected peer visibility in assigned work: %v, want %v", found, visible)
		}
		ledger, err := store.PlanningForTest(repo).MyWorkTime(ctx, admin, planningfixture.WorkTimeEntryListInput{StartDate: date, EndDate: date})
		must(t, err)
		var minutes int64
		if visible {
			minutes = 25
		}
		if ledger.TotalActualMinutes != minutes || ledger.Days[0].ActualMinutes != minutes ||
			(ledger.EntryCount != 0) != visible || (len(ledger.Items) != 0) != visible {
			t.Fatalf("unexpected peer visibility in personal ledger: %+v, want %d minutes", ledger, minutes)
		}
		links, err := crossSpace.ListCrossSpaceRecordLinks(ctx, store.CrossSpaceActorForTest(admin), source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{})
		must(t, err)
		if (len(links.Items) != 0) != visible || (len(links.Relations) != 0) != visible {
			t.Fatalf("unexpected peer visibility in cross-space links: %+v, want %v", links, visible)
		}
		inbox, err := notifications.MemberNotifications(ctx, openPlatformSubject(admin), notificationfixture.MemberNotificationQuery{})
		must(t, err)
		if (len(inbox.Items) != 0) != visible || (inbox.UnreadCount != 0) != visible {
			t.Fatalf("unexpected peer visibility in member inbox: %+v, want %v", inbox, visible)
		}
	}
	assertVisible(true)
	// Exercise both halves of the visibility invariant without depending on the
	// lifecycle command implementation or its authorization policy.
	_, err = db.ExecContext(ctx, `UPDATE projects SET deleted_at=clock_timestamp(),deleted_by_member_id=$3,lifecycle_revision=2
		WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, target.ID, admin.MemberID)
	must(t, err)
	assertVisible(false)
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(admin), source.ID, anchor.ID, candidateQuery)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = notifications.MarkMemberNotificationRead(ctx, openPlatformSubject(admin), notificationID)
	requireDomainError(t, err, http.StatusNotFound, "member_notification_not_found")
	_, err = db.ExecContext(ctx, `UPDATE projects SET deleted_at=NULL,deleted_by_member_id=NULL,lifecycle_revision=3
		WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, target.ID)
	must(t, err)
	assertVisible(true)
}

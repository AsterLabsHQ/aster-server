package api_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/contracts/automationcontract"
	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/notificationcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/pgfixture"
	"ones.local/backend/internal/tools/testworld/projectfixture"
)

func TestProjectRecycleIndirectAccessOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	notifications := world.Notifications
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	source := createLifecycleLinkProject(t, world, admin, "Active anchor project")
	target := createLifecycleLinkProject(t, world, admin, "Recyclable peer project")
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), target.ID, editor.MemberID, "editor")
	must(t, err)
	installation := installStatusAutomationApp(t, world, admin, target)
	_, err = world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), target.ID, "notify-peer", automationcontract.AutomationRuleInput{
		Name: "Notify peer assignees", InstallationID: installation.Installation.ID, Enabled: true,
		Trigger: automationcontract.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"},
		Action: automationcontract.AutomationAction{Kind: "send_notification", Recipients: []automationcontract.AutomationNotificationRecipient{{Kind: "record_assignees"}},
			NotificationTemplate: &notificationcontract.NotificationTemplate{Title: "Review peer work"}},
	})
	must(t, err)
	anchor, err := world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, admin), source.ID, workitemcontract.CreateWorkItemInput{
		Title: "Anchor", TypeID: "bug", WorkflowID: "regular",
	}, "")
	must(t, err)
	peer, err := world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, editor), target.ID, workitemcontract.CreateWorkItemInput{
		Title: "Peer", TypeID: "bug", WorkflowID: "regular", AssigneeIDs: []string{admin.MemberID},
	}, "")
	must(t, err)
	drainAutomation(t, ctx, world)
	inbox, err := notifications.MemberNotifications(ctx, identityTestSubject(t, admin), notificationcontract.MemberNotificationQuery{})
	must(t, err)
	if len(inbox.Items) != 1 || inbox.UnreadCount != 1 || inbox.Items[0].RecordID != peer.ID {
		t.Fatalf("expected an unread notice for the peer: %+v", inbox)
	}
	notificationID := inbox.Items[0].ID
	date := "2026-12-07"
	_, err = world.Planning.CreateWorkTimeEntry(ctx, identityTestSubject(t, admin), admin.RequestID, target.ID, peer.ID, planning.CreateWorkTimeEntryInput{
		WorkDate: date, Minutes: 25,
	}, "project-recycle-indirect-work-time")
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, notificationCrossSpaceActor(admin), source.SpaceID, crossspacecontract.CreateCrossSpaceRelationInput{
		Name: "Peers", ReverseName: "Anchors",
		Source: crossspacecontract.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug"},
		Target: crossspacecontract.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug"},
	})
	must(t, err)
	_, err = crossSpace.AcceptCrossSpaceRelation(ctx, notificationCrossSpaceActor(admin), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	candidateQuery := crossspacecontract.CrossSpaceCandidateQueryInput{RelationID: relation.ID}
	candidates, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, notificationCrossSpaceActor(admin), source.ID, anchor.ID, candidateQuery)
	must(t, err)
	if len(candidates.Items) != 1 || candidates.Items[0].ID != peer.ID {
		t.Fatalf("peer fixture was not linkable: %+v", candidates)
	}
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, notificationCrossSpaceActor(admin), source.ID, anchor.ID, crossspacecontract.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: peer.ID,
	})
	must(t, err)

	assertVisible := func(visible bool) {
		t.Helper()
		work, err := world.WorkItems.MyWork(ctx, workItemActorForAPITest(t, admin), workitemcontract.MyWorkQuery{Limit: 100})
		must(t, err)
		if found := slices.ContainsFunc(work.Items, func(item workitemcontract.MyWorkItem) bool {
			return item.Project.ID == target.ID && item.Record.ID == peer.ID
		}); found != visible {
			t.Fatalf("unexpected peer visibility in assigned work: %v, want %v", found, visible)
		}
		ledger, err := world.Planning.MyWorkTime(ctx, identityTestSubject(t, admin), planning.WorkTimeEntryListInput{StartDate: date, EndDate: date})
		must(t, err)
		var minutes int64
		if visible {
			minutes = 25
		}
		if ledger.TotalActualMinutes != minutes || ledger.Days[0].ActualMinutes != minutes ||
			(ledger.EntryCount != 0) != visible || (len(ledger.Items) != 0) != visible {
			t.Fatalf("unexpected peer visibility in personal ledger: %+v, want %d minutes", ledger, minutes)
		}
		links, err := crossSpace.ListCrossSpaceRecordLinks(ctx, notificationCrossSpaceActor(admin), source.ID, anchor.ID, crossspacecontract.CrossSpaceLinkQueryInput{})
		must(t, err)
		if (len(links.Items) != 0) != visible || (len(links.Relations) != 0) != visible {
			t.Fatalf("unexpected peer visibility in cross-space links: %+v, want %v", links, visible)
		}
		inbox, err := notifications.MemberNotifications(ctx, identityTestSubject(t, admin), notificationcontract.MemberNotificationQuery{})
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
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, notificationCrossSpaceActor(admin), source.ID, anchor.ID, candidateQuery)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = notifications.MarkMemberNotificationRead(ctx, identityTestSubject(t, admin), notificationID, inbox.Items[0].MergeCount)
	requireDomainError(t, err, http.StatusNotFound, "member_notification_not_found")
	_, err = db.ExecContext(ctx, `UPDATE projects SET deleted_at=NULL,deleted_by_member_id=NULL,lifecycle_revision=3
		WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, target.ID)
	must(t, err)
	assertVisible(true)
}

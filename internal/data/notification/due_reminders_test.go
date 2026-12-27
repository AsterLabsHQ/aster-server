package notification_test

import (
	"os"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestMain(m *testing.M) { os.Exit(pgfixture.Run(m)) }

func dueTestSubject(t *testing.T, tenantID, memberID string) authz.Subject {
	t.Helper()
	subject, err := authz.NewMemberSubject(tenantID, memberID)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

func dueTestMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestDueRemindersOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	reminders := notification.NewDueReminders(platformdb.NewTxManager(db))

	ownerSub := dueTestSubject(t, schema.DemoTenantID, schema.DemoMemberID)
	assigneeSub := dueTestSubject(t, schema.DemoTenantID, "chen")
	nodeHandlerSub := dueTestSubject(t, schema.DemoTenantID, "zhou")
	mutedSub := dueTestSubject(t, schema.DemoTenantID, "lin")

	defActor := func(sub authz.Subject) definitionbiz.Actor { return definitionbiz.Actor{Subject: sub} }
	wiActor := func(sub authz.Subject) workitemmodel.Actor { return workitemmodel.Actor{Subject: sub} }
	planActor := func(sub authz.Subject) planningmodel.Actor { return planningmodel.Actor{Subject: sub} }

	space, err := world.Definition.CreateSpace(ctx, defActor(ownerSub), "到期扫描空间")
	dueTestMust(t, err)
	// Set space time zone to Asia/Shanghai to verify civil-date calculation.
	_, err = world.Definition.UpdateSpaceSettings(ctx, defActor(ownerSub), space.ID, definitionbiz.UpdateSpaceSettingsInput{
		ExpectedRevision: 1, Name: space.Name, BaseTimeZone: "Asia/Shanghai",
	})
	dueTestMust(t, err)

	def := projectfixture.BatchWorkflowMigrationDefinition()
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, defActor(ownerSub),
		configmodel.CreateProjectInput{Name: "到期提醒项目", SpaceID: space.ID}, def)
	dueTestMust(t, err)
	for _, memberID := range []string{assigneeSub.MemberID(), nodeHandlerSub.MemberID(), mutedSub.MemberID()} {
		_, err = world.Definition.SetProjectMember(ctx, defActor(ownerSub), project.ID, memberID, "editor")
		dueTestMust(t, err)
	}

	// Mute this project for mutedSub.
	_, err = world.Notifications.UpdateMemberNotificationPreferences(ctx, mutedSub, notificationfixture.UpdatePreferencesInput{
		ExpectedRevision: 0,
		MutedKinds:       []string{},
		MutedProjectIDs:  []string{project.ID},
	})
	dueTestMust(t, err)

	// Open item due 2026-06-10 assigned to assigneeSub and mutedSub.
	openItem, err := world.WorkItems.CreateWorkItem(ctx, wiActor(ownerSub), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID:      "issue",
		Title:       "到期事项",
		AssigneeIDs: []string{assigneeSub.MemberID(), mutedSub.MemberID()},
		Schedule:    &workitemmodel.Schedule{DueDate: "2026-06-10"},
	}, "")
	dueTestMust(t, err)

	// Done item due 2026-06-10 must NOT trigger due notifications.
	doneItem, err := world.WorkItems.CreateWorkItem(ctx, wiActor(ownerSub), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID:      "issue",
		Title:       "已完成事项",
		AssigneeIDs: []string{assigneeSub.MemberID()},
		Schedule:    &workitemmodel.Schedule{DueDate: "2026-06-10"},
	}, "")
	dueTestMust(t, err)
	// Commands return no composite revision; it comes from a read.
	revision := func(recordID string) workitemmodel.WorkItemRevision {
		t.Helper()
		current, err := world.WorkItems.Record(ctx, wiActor(ownerSub), project.ID, recordID)
		dueTestMust(t, err)
		return current.WorkItemRevision
	}
	for _, status := range []string{"reviewing", "closed"} {
		_, err = world.WorkItems.UpdateWorkItem(ctx, wiActor(ownerSub), project.ID, doneItem.ID, workitemmodel.UpdateWorkItemInput{
			Revision: revision(doneItem.ID), Status: &status,
		})
		dueTestMust(t, err)
	}

	// Active node (intake) handled by nodeHandlerSub with node due date 2026-06-10.
	nodeItem, err := world.WorkItems.CreateWorkItem(ctx, wiActor(ownerSub), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID:          "delivery",
		Title:           "节点到期事项",
		RoleAssignments: map[string][]string{"lead": {nodeHandlerSub.MemberID()}},
	}, "")
	dueTestMust(t, err)
	plan, err := world.Planning.RecordPlan(ctx, planActor(ownerSub), project.ID, nodeItem.ID)
	dueTestMust(t, err)
	_, err = world.Planning.UpdateRecordPlan(ctx, planActor(ownerSub), project.ID, nodeItem.ID, planningmodel.UpdateRecordPlanInput{
		RecordRevision:   planningmodel.WorkItemRevision(revision(nodeItem.ID)),
		SettingsRevision: *plan.Settings.FullRevision,
		RecordPlanSettings: planningmodel.RecordPlanSettings{
			NodeSchedules: []planningmodel.RecordPlanNodeSchedule{
				{NodeID: "intake", Schedule: planningmodel.Schedule{DueDate: "2026-06-10"}},
			},
		},
	})
	dueTestMust(t, err)

	dueInbox := func(sub authz.Subject) []notificationfixture.MemberNotification {
		t.Helper()
		page, err := world.Notifications.MemberNotifications(ctx, sub, notificationfixture.MemberNotificationQuery{
			ProjectID: project.ID, Kind: notificationmodel.WorkItemDueKind,
		})
		dueTestMust(t, err)
		return page.Items
	}

	// 2026-06-08 17:00 UTC is 2026-06-09 01:00 in Asia/Shanghai (day before 2026-06-10).
	dayBefore := time.Date(2026, 6, 8, 17, 0, 0, 0, time.UTC)
	n, err := reminders.NotifyDueWorkItemsAt(ctx, dayBefore)
	dueTestMust(t, err)
	if n != 2 {
		t.Fatalf("day-before scan wrote %d notices, want 2 (1 item + 1 node)", n)
	}

	// Second scan on the same day must not notify again.
	n, err = reminders.NotifyDueWorkItemsAt(ctx, dayBefore.Add(2*time.Hour))
	dueTestMust(t, err)
	if n != 0 {
		t.Fatalf("second scan on same day wrote %d duplicate notices", n)
	}

	// Muted project member got 0 due notices.
	if items := dueInbox(mutedSub); len(items) != 0 {
		t.Fatalf("muted member received due notices: %+v", items)
	}

	// Assignee got 1 due_soon notice for openItem only (not doneItem).
	assigneeItems := dueInbox(assigneeSub)
	if len(assigneeItems) != 1 || assigneeItems[0].RecordID != openItem.ID ||
		assigneeItems[0].Content == nil || assigneeItems[0].Content.Due == nil ||
		assigneeItems[0].Content.Due.Phase != notificationmodel.DuePhaseSoon ||
		assigneeItems[0].Content.Due.DueDate != "2026-06-10" ||
		assigneeItems[0].Content.WorkItem == nil || assigneeItems[0].Content.WorkItem.Title != "到期事项" {
		t.Fatalf("unexpected item due_soon notice: %+v", assigneeItems)
	}

	// Node handler got 1 due_soon notice for active node intake.
	nodeItems := dueInbox(nodeHandlerSub)
	if len(nodeItems) != 1 || nodeItems[0].RecordID != nodeItem.ID ||
		nodeItems[0].Content == nil || nodeItems[0].Content.Due == nil ||
		nodeItems[0].Content.Due.Phase != notificationmodel.DuePhaseSoon ||
		nodeItems[0].Content.Node == nil || nodeItems[0].Content.Node.NodeID != "intake" ||
		nodeItems[0].Content.Link == nil || nodeItems[0].Content.Link.NodeID != "intake" {
		t.Fatalf("unexpected node due_soon notice: %+v", nodeItems)
	}

	// Day after due date: 2026-06-11 02:00 Asia/Shanghai == 2026-06-10 18:00 UTC.
	dayAfter := time.Date(2026, 6, 10, 18, 0, 0, 0, time.UTC)
	n, err = reminders.NotifyDueWorkItemsAt(ctx, dayAfter)
	dueTestMust(t, err)
	if n != 2 {
		t.Fatalf("day-after scan wrote %d notices, want 2", n)
	}
	if items := dueInbox(assigneeSub); len(items) != 2 || items[0].Content.Due.Phase != notificationmodel.DuePhaseOverdue {
		t.Fatalf("expected due_soon + overdue notices for assignee, got: %+v", items)
	}

	// Changing due date to 2026-06-15 allows notifying again on 2026-06-14.
	_, err = world.WorkItems.UpdateWorkItem(ctx, wiActor(ownerSub), project.ID, openItem.ID, workitemmodel.UpdateWorkItemInput{
		Revision: revision(openItem.ID),
		Schedule: &workitemmodel.Schedule{DueDate: "2026-06-15"},
	})
	dueTestMust(t, err)
	newDayBefore := time.Date(2026, 6, 14, 1, 0, 0, 0, time.UTC) // 2026-06-14 09:00 Asia/Shanghai
	n, err = reminders.NotifyDueWorkItemsAt(ctx, newDayBefore)
	dueTestMust(t, err)
	if n != 1 {
		t.Fatalf("changed due date scan wrote %d notices, want 1", n)
	}

	// Changing due date back to 2026-06-10 must NOT notify the same date twice.
	_, err = world.WorkItems.UpdateWorkItem(ctx, wiActor(ownerSub), project.ID, openItem.ID, workitemmodel.UpdateWorkItemInput{
		Revision: revision(openItem.ID),
		Schedule: &workitemmodel.Schedule{DueDate: "2026-06-10"},
	})
	dueTestMust(t, err)
	n, err = reminders.NotifyDueWorkItemsAt(ctx, dayBefore)
	dueTestMust(t, err)
	if n != 0 {
		t.Fatalf("reverting to previously notified due date wrote %d duplicate notices", n)
	}

	// Muting the kind suppresses new due notifications.
	_, err = world.Notifications.UpdateMemberNotificationPreferences(ctx, assigneeSub, notificationfixture.UpdatePreferencesInput{
		ExpectedRevision: 0, MutedKinds: []string{notificationmodel.WorkItemDueKind}, MutedProjectIDs: []string{},
	})
	dueTestMust(t, err)
	_, err = world.WorkItems.UpdateWorkItem(ctx, wiActor(ownerSub), project.ID, openItem.ID, workitemmodel.UpdateWorkItemInput{
		Revision: revision(openItem.ID),
		Schedule: &workitemmodel.Schedule{DueDate: "2026-06-20"},
	})
	dueTestMust(t, err)
	n, err = reminders.NotifyDueWorkItemsAt(ctx, time.Date(2026, 6, 19, 1, 0, 0, 0, time.UTC))
	dueTestMust(t, err)
	if n != 0 {
		t.Fatalf("the muted kind still wrote %d notices", n)
	}
}

func TestDueRemindersSkipTerminatedAndFrozenOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	reminders := notification.NewDueReminders(platformdb.NewTxManager(db))

	ownerSub := dueTestSubject(t, schema.DemoTenantID, schema.DemoMemberID)
	assigneeSub := dueTestSubject(t, schema.DemoTenantID, "chen")
	defActor := func(sub authz.Subject) definitionbiz.Actor { return definitionbiz.Actor{Subject: sub} }
	wiActor := func(sub authz.Subject) workitemmodel.Actor { return workitemmodel.Actor{Subject: sub} }

	space, err := world.Definition.CreateSpace(ctx, defActor(ownerSub), "终止冻结到期空间")
	dueTestMust(t, err)
	_, err = world.Definition.UpdateSpaceSettings(ctx, defActor(ownerSub), space.ID, definitionbiz.UpdateSpaceSettingsInput{
		ExpectedRevision: 1, Name: space.Name, BaseTimeZone: "Asia/Shanghai",
	})
	dueTestMust(t, err)

	def := projectfixture.BatchWorkflowMigrationDefinition()
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, defActor(ownerSub),
		configmodel.CreateProjectInput{Name: "终止冻结到期项目", SpaceID: space.ID}, def)
	dueTestMust(t, err)
	_, err = world.Definition.SetProjectMember(ctx, defActor(ownerSub), project.ID, assigneeSub.MemberID(), "editor")
	dueTestMust(t, err)

	revision := func(recordID string) workitemmodel.WorkItemRevision {
		t.Helper()
		current, err := world.WorkItems.Record(ctx, wiActor(ownerSub), project.ID, recordID)
		dueTestMust(t, err)
		return current.WorkItemRevision
	}
	createDue := func(title string) workitemmodel.Record {
		t.Helper()
		item, err := world.WorkItems.CreateWorkItem(ctx, wiActor(ownerSub), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID:      "issue",
			Title:       title,
			AssigneeIDs: []string{assigneeSub.MemberID()},
			Schedule:    &workitemmodel.Schedule{DueDate: "2026-07-10"},
		}, "")
		dueTestMust(t, err)
		return item
	}

	openItem := createDue("正常事项")
	terminatedItem := createDue("已终止事项")
	frozenItem := createDue("已冻结事项")

	_, err = world.WorkItems.TerminateRecord(ctx, wiActor(ownerSub), project.ID, terminatedItem.ID, workitemmodel.TerminateRecordInput{
		Revision: revision(terminatedItem.ID),
	})
	dueTestMust(t, err)
	_, err = world.WorkItems.FreezeRecord(ctx, wiActor(ownerSub), project.ID, frozenItem.ID, workitemmodel.FreezeRecordInput{
		Revision: revision(frozenItem.ID),
	})
	dueTestMust(t, err)

	// Day before due date: only openItem triggers a due reminder.
	dayBefore := time.Date(2026, 7, 8, 17, 0, 0, 0, time.UTC)
	n, err := reminders.NotifyDueWorkItemsAt(ctx, dayBefore)
	dueTestMust(t, err)
	if n != 1 {
		t.Fatalf("day-before scan wrote %d notices, want 1 (open item only)", n)
	}
	page, err := world.Notifications.MemberNotifications(ctx, assigneeSub, notificationfixture.MemberNotificationQuery{
		ProjectID: project.ID, Kind: notificationmodel.WorkItemDueKind,
	})
	dueTestMust(t, err)
	if len(page.Items) != 1 || page.Items[0].RecordID != openItem.ID {
		t.Fatalf("expected reminder only for open item, got %+v", page.Items)
	}

	// Resuming and unfreezing restores reminder eligibility on the next scan.
	_, err = world.WorkItems.ResumeRecord(ctx, wiActor(ownerSub), project.ID, terminatedItem.ID, workitemmodel.ResumeRecordInput{
		Revision: revision(terminatedItem.ID),
	})
	dueTestMust(t, err)
	_, err = world.WorkItems.UnfreezeRecord(ctx, wiActor(ownerSub), project.ID, frozenItem.ID, workitemmodel.UnfreezeRecordInput{
		Revision: revision(frozenItem.ID),
	})
	dueTestMust(t, err)

	n, err = reminders.NotifyDueWorkItemsAt(ctx, dayBefore.Add(time.Hour))
	dueTestMust(t, err)
	if n != 2 {
		t.Fatalf("post-resume/unfreeze scan wrote %d notices, want 2", n)
	}
}

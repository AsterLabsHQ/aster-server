package automation_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func assignmentProject(t *testing.T) (*projectfixture.World, testworld.Actor, definitionmodel.Project, openplatformfixture.ApplicationInstallationCredential) {
	t.Helper()
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "指派规则")
	must(t, err)
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActor(admin),
		configmodel.CreateProjectInput{Name: "交付分工", SpaceID: space.ID}, configmodel.ProjectDefinition{
			Revision: 1,
			Types: []configmodel.ProjectWorkItemType{
				{ID: "delivery", Key: "delivery", Name: "交付", RoleIDs: []string{"qa"}},
				{ID: "review", Key: "review", Name: "复核"},
			},
			Roles: []configmodel.ProjectRoleDefinition{{ID: "qa", Key: "qa", Name: "测试"}},
		})
	must(t, err)
	for _, id := range []string{"lin", "chen", "zhou"} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, id, "editor")
		must(t, err)
	}
	return world, admin, project, installStatusAutomationApp(t, world, admin, project)
}

func grantAssignment(t *testing.T, world *projectfixture.World, admin testworld.Actor, projectID, installationID string, allowed bool) {
	t.Helper()
	_, err := world.OpenPlatform.PutApplicationProjectGrant(t.Context(), actorSubject(admin), "grant-assignment", installationID, projectID,
		openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: &allowed})
	must(t, err)
}

func TestAutomationAssignmentStepsOnPostgres(t *testing.T) {
	ctx := t.Context()
	world, admin, project, credential := assignmentProject(t)
	caller, installationID := automationActor(admin), credential.Installation.ID
	const event = "work_item.assignees_changed"
	input := automationmodel.AutomationRuleInput{
		Name: "交接并通知", InstallationID: installationID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{TypeID: "delivery", EventType: event},
		Actions: []automationmodel.AutomationAction{
			{Kind: "set_assignees", Assignees: &automationmodel.AutomationAssignees{Kind: "members", MemberIDs: []string{"lin", "chen"}, Mode: "replace"}},
			{Kind: "set_assignees", Assignees: &automationmodel.AutomationAssignees{Kind: "role", RoleID: "qa", Mode: "add"}},
			{Kind: "set_assignees", Assignees: &automationmodel.AutomationAssignees{Kind: "creator", Mode: "add"}},
			{Kind: "set_assignees", Assignees: &automationmodel.AutomationAssignees{Kind: "creator", Mode: "replace", OnlyIfUnassigned: true}},
			{Kind: "send_notification", Recipients: []automationmodel.AutomationNotificationRecipient{{Kind: "record_assignees"}},
				NotificationTemplate: &notificationmodel.NotificationTemplate{Title: "请核对交付"}},
		},
	}
	_, err := world.Automation.PutAutomationRule(ctx, caller, project.ID, "handoff", input)
	requireDomainError(t, err, http.StatusForbidden, "automation_assignment_forbidden")
	grantAssignment(t, world, admin, project.ID, installationID, true)
	executors, err := world.Automation.ListProjectAutomationExecutors(ctx, caller, project.ID)
	must(t, err)
	if len(executors) != 1 || executors[0].ID != installationID || !executors[0].AutomationAssign {
		t.Fatalf("rule editor lost assignment permission: %+v", executors)
	}
	rule, err := world.Automation.PutAutomationRule(ctx, caller, project.ID, "handoff", input)
	must(t, err)
	saved, err := world.Automation.GetAutomationRule(ctx, caller, project.ID, rule.ID)
	must(t, err)
	if len(saved.Actions) != 5 || !saved.Action.IsZero() || saved.Actions[0].Assignees == nil ||
		!slices.Equal(saved.Actions[0].Assignees.MemberIDs, []string{"lin", "chen"}) ||
		saved.Actions[1].Assignees == nil || saved.Actions[1].Assignees.RoleID != "qa" || saved.Actions[1].Assignees.Mode != "add" ||
		saved.Actions[3].Assignees == nil || !saved.Actions[3].Assignees.OnlyIfUnassigned {
		t.Fatalf("lost ordered assignment settings: %+v", saved)
	}
	record, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "待验收", RoleAssignments: map[string][]string{"qa": {"zhou"}},
	}, "")
	must(t, err)
	change := workitemtx.UpdateRecordTxInput{Revision: record.Revision, AssigneeIDs: []string{"zhou"}}
	app := issueEventTestPrincipal(t, world, credential, nil)
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActor(app), project.ID, record.ID, change)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	source, err := world.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, record.ID, change)
	must(t, err)
	eventID := statusAutomationEventID(t, world.DB(), admin, project, source, event)
	_, err = world.DB().ExecContext(ctx, `UPDATE tenant_members SET disabled_at=statement_timestamp()
		WHERE (tenant_id,id)=($1,'lin')`, admin.TenantID)
	must(t, err)
	preview, err := world.Automation.PreviewAutomationRule(ctx, caller, project.ID, rule.ID, automationmodel.AutomationPreviewInput{EventID: eventID})
	must(t, err)
	want := []string{"chen", admin.MemberID, "zhou"}
	if preview.Status != "would_apply" || len(preview.Steps) != 5 || preview.Steps[0].AssigneeResult == nil ||
		preview.Steps[0].AssigneeResult.ExcludedCount != 1 || preview.Steps[2].AssigneeResult == nil ||
		!slices.Equal(preview.Steps[2].AssigneeResult.MemberIDs, want) || preview.Steps[3].ReasonCode != "automation_already_assigned" ||
		len(preview.Steps[4].RecipientResolution) != 1 || !slices.Equal(preview.Steps[4].RecipientResolution[0].MemberIDs, []string{"chen", "zhou"}) {
		t.Fatalf("inconsistent preview: %+v", preview)
	}
	read := func() workitemmodel.Record {
		t.Helper()
		current, err := world.WorkItems.Record(ctx, workItemActor(admin), project.ID, record.ID)
		must(t, err)
		return current
	}
	if current := read(); current.Revision != source.Revision || !slices.Equal(current.AssigneeIDs, change.AssigneeIDs) {
		t.Fatalf("preview changed the source: %+v", current)
	}
	drainAutomation(t, ctx, world)
	if current := read(); current.Revision != source.Revision+3 || !slices.Equal(current.AssigneeIDs, want) {
		t.Fatalf("wrong result after ordered steps: %+v", current)
	}
	// Replay the same event log entry after the worker has already committed its receipt.
	_, err = world.DB().ExecContext(ctx, `UPDATE automation_rule_progress SET last_position=0
		WHERE (tenant_id,project_id,rule_id,rule_revision)=($1,$2,$3,$4)`, admin.TenantID, project.ID, rule.ID, rule.Revision)
	must(t, err)
	drainAutomation(t, ctx, world)
	if current := read(); current.Revision != source.Revision+3 {
		t.Fatalf("duplicate event reapplied assignments: %+v", current)
	}
	page, err := world.Automation.ListAutomationRuns(ctx, caller, project.ID, rule.ID, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].EventID != eventID || page.Items[0].Status != "succeeded" {
		t.Fatalf("assignment events retriggered the rule: %+v", page.Items)
	}
	run := page.Items[0]
	if len(run.Steps) != 5 || run.Steps[0].AssigneeResult == nil || run.Steps[0].AssigneeResult.ExcludedCount != 1 ||
		run.Steps[2].ResultRecordID != source.ID || run.Steps[2].AssigneeResult == nil || run.Steps[2].AssigneeResult.AssignedCount != 3 ||
		run.Steps[2].AssigneeResult.MemberIDs != nil || run.Steps[3].Status != "skipped" || run.Steps[4].Status != "succeeded" {
		t.Fatalf("wrong assignment receipts: %+v", run.Steps)
	}
	var count int
	must(t, world.DB().QueryRowContext(ctx, `SELECT count(*) FROM audit_events a JOIN event_outbox o ON o.event_id=a.id
		WHERE (a.tenant_id,a.project_id,a.resource_id,a.event_type)=($1,$2,$3,$4)
		AND a.actor_automation_run_id=$5 AND a.actor_installation_id=$6 AND a.actor_member_id IS NULL
		AND o.customer_visible AND o.customer_payload->'data'='{}'::jsonb`,
		admin.TenantID, project.ID, source.ID, event, run.ID, installationID).Scan(&count))
	if count != 3 {
		t.Fatalf("got %d attributed assignment events", count)
	}
	member := actorSubject(testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"})
	for _, kind := range []string{"work_item_assigned", "automation_work_item"} {
		inbox, err := world.Notifications.MemberNotifications(ctx, member, notificationfixture.MemberNotificationQuery{Kind: kind})
		must(t, err)
		if len(inbox.Items) != 1 || inbox.Items[0].RecordID != record.ID {
			t.Fatalf("expected one %s notification, got %+v", kind, inbox.Items)
		}
	}
}

func TestAutomationAssignmentGuardsOnPostgres(t *testing.T) {
	ctx := t.Context()
	world, admin, project, credential := assignmentProject(t)
	caller, installationID := automationActor(admin), credential.Installation.ID
	const event = "work_item.created"
	rule := automationmodel.AutomationRuleInput{
		Name: "指派权限", InstallationID: installationID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{TypeID: "delivery", EventType: event},
		Action: automationmodel.AutomationAction{Kind: "set_assignees", Assignees: &automationmodel.AutomationAssignees{
			Kind: "members", Mode: "replace", MemberIDs: []string{"lin"},
		}},
	}
	due := "2026-05-01"
	_, err := world.Automation.PutAutomationRule(ctx, caller, project.ID, "legacy", automationmodel.AutomationRuleInput{
		Name: "设置日期", InstallationID: installationID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{TypeID: "review", EventType: event},
		Action:  automationmodel.AutomationAction{Kind: "set_dates", DueDate: &due},
	})
	must(t, err)
	grant := func(allow bool) { grantAssignment(t, world, admin, project.ID, installationID, allow) }
	grant(true)
	save := func(publisher testworld.Actor) {
		t.Helper()
		saved, err := world.Automation.PutAutomationRule(ctx, automationActor(publisher), project.ID, "assign", rule)
		must(t, err)
		rule.ExpectedRevision = saved.Revision
	}
	create := func() workitemmodel.Record {
		t.Helper()
		source, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "delivery", Title: "待指派", Schedule: &workitemmodel.Schedule{StartDate: "2026-06-10"},
		}, "")
		must(t, err)
		return source
	}
	read := func(id string) workitemmodel.Record {
		t.Helper()
		current, err := world.WorkItems.Record(ctx, workItemActor(admin), project.ID, id)
		must(t, err)
		return current
	}
	checkFailure := func(source workitemmodel.Record, step int, reason string) automationmodel.AutomationRun {
		t.Helper()
		eventID := statusAutomationEventID(t, world.DB(), admin, project, source, event)
		before := read(source.ID)
		preview, err := world.Automation.PreviewAutomationRule(ctx, caller, project.ID, "assign", automationmodel.AutomationPreviewInput{EventID: eventID})
		must(t, err)
		if preview.Status != "failed" || len(preview.Steps) <= step || preview.Steps[step].ReasonCode != reason {
			t.Fatalf("expected preview failure %s, got %+v", reason, preview)
		}
		drainAutomation(t, ctx, world)
		runs, err := world.Automation.ListAutomationRuns(ctx, caller, project.ID, "assign", automationmodel.RecordPageQuery{})
		must(t, err)
		if len(runs.Items) == 0 || runs.Items[0].EventID != eventID || runs.Items[0].Status != "failed" ||
			len(runs.Items[0].Steps) <= step || runs.Items[0].Steps[step].ReasonCode != reason {
			t.Fatalf("expected run failure %s, got %+v", reason, runs.Items)
		}
		if after := read(source.ID); after.Revision != before.Revision || !slices.Equal(after.AssigneeIDs, before.AssigneeIDs) {
			t.Fatalf("%s left a source change: %+v", reason, after)
		}
		return runs.Items[0]
	}
	save(admin)
	queued := create()
	grant(false)
	grant(true)
	checkFailure(queued, 0, "automation_assignment_forbidden")
	unrelated, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID,
		workitemmodel.CreateWorkItemInput{TypeID: "review", Title: "复核"}, "")
	must(t, err)
	drainAutomation(t, ctx, world)
	if current := read(unrelated.ID); current.Schedule == nil || current.Schedule.DueDate != due {
		t.Fatal("assignment regrant invalidated an unrelated rule")
	}
	rule.Conditions = []automationmodel.AutomationCondition{{Property: "assignee", Operator: automationmodel.ConditionOperatorIsSet}}
	save(admin)
	unassigned := create()
	drainAutomation(t, ctx, world)
	page, err := world.Automation.ListAutomationRuns(ctx, caller, project.ID, "assign", automationmodel.RecordPageQuery{})
	must(t, err)
	if len(page.Items) == 0 || page.Items[0].SourceRecordID != unassigned.ID || len(page.Items[0].Steps) != 1 ||
		page.Items[0].Steps[0].Status != "skipped" || page.Items[0].Steps[0].ReasonCode != "conditions_not_met" {
		t.Fatalf("missing assignment skip reason: %+v", page.Items)
	}
	rule.Conditions = nil
	save(admin)
	frozen := create()
	_, err = world.WorkItems.FreezeRecord(ctx, workItemActor(admin), project.ID, frozen.ID,
		workitemmodel.FreezeRecordInput{Revision: read(frozen.ID).WorkItemRevision})
	must(t, err)
	checkFailure(frozen, 0, "record_frozen")

	target := create()
	_, err = world.DB().ExecContext(ctx, `UPDATE tenant_members SET disabled_at=statement_timestamp()
		WHERE (tenant_id,id)=($1,'lin')`, admin.TenantID)
	must(t, err)
	failed := checkFailure(target, 0, "automation_no_eligible_assignees")
	if result := failed.Steps[0].AssigneeResult; result == nil || result.ExcludedCount != 1 || result.AssignedCount != 0 {
		t.Fatalf("missing exclusion count: %+v", result)
	}
	_, err = world.Automation.PutAutomationRule(ctx, caller, project.ID, "assign", rule)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_assignee")

	rule.Action.Assignees.MemberIDs = []string{"chen"}
	publisher := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, publisher.MemberID, "admin")
	must(t, err)
	save(publisher)
	queued = create()
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, publisher.MemberID, "editor")
	must(t, err)
	checkFailure(queued, 0, "automation_assignment_forbidden")

	rule.Actions = []automationmodel.AutomationAction{rule.Action, {Kind: "set_dates", DueDate: &due}}
	rule.Action = automationmodel.AutomationAction{}
	save(admin)
	rolledBack := checkFailure(create(), 1, "invalid_schedule_range")
	if step := rolledBack.Steps[0]; step.Status != "skipped" || step.AssigneeResult != nil || step.ResultRecordID != "" {
		t.Fatalf("rollback left an assignment receipt: %+v", step)
	}
	var events int
	must(t, world.DB().QueryRowContext(ctx, `SELECT count(*) FROM audit_events
		WHERE (tenant_id,project_id,actor_automation_run_id)=($1,$2,$3)`, admin.TenantID, project.ID, rolledBack.ID).Scan(&events))
	inbox, err := world.Notifications.MemberNotifications(ctx, actorSubject(testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}),
		notificationfixture.MemberNotificationQuery{Kind: "work_item_assigned"})
	must(t, err)
	if events != 0 || len(inbox.Items) != 0 {
		t.Fatalf("rollback left %d events or %d personal notices", events, len(inbox.Items))
	}

	queued = create()
	draft := readAutomationProjectDefinition(t, world, admin, project.ID)
	for i := range draft.Types {
		if draft.Types[i].ID == "delivery" {
			draft.Types[i].ActionPolicy = &configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{Creator: true}}
		}
	}
	publishAutomationProjectDefinition(t, world, admin, project.ID, draft)
	checkFailure(queued, 0, "record_action_forbidden")

	// A publisher who can still read the item cannot lend that access to the installation.
	hidden := create()
	eventID := statusAutomationEventID(t, world.DB(), admin, project, hidden, event)
	_, err = world.DB().ExecContext(ctx, `UPDATE entity_types SET visibility='participants'
		WHERE (tenant_id,project_id,id)=($1,$2,'delivery')`, admin.TenantID, project.ID)
	must(t, err)
	_, err = world.Automation.PreviewAutomationRule(ctx, caller, project.ID, "assign", automationmodel.AutomationPreviewInput{EventID: eventID})
	requireDomainError(t, err, http.StatusNotFound, "automation_event_not_found")
	drainAutomation(t, ctx, world)
	var receipts int
	must(t, world.DB().QueryRowContext(ctx, `SELECT count(*) FROM automation_runs
		WHERE (tenant_id,project_id,source_record_id)=($1,$2,$3)`, admin.TenantID, project.ID, hidden.ID).Scan(&receipts))
	if current := read(hidden.ID); receipts != 0 || current.Revision != hidden.Revision || len(current.AssigneeIDs) != 0 {
		t.Fatalf("hidden source produced %d receipts or a change: %+v", receipts, current)
	}
}

func TestAutomationAssignmentCollectionPreviewOnPostgres(t *testing.T) {
	ctx := t.Context()
	world, admin, project, credential := assignmentProject(t)
	installationID := credential.Installation.ID
	grantAssignment(t, world, admin, project.ID, installationID, true)
	item, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID,
		workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "待交接"}, "")
	must(t, err)
	rule, err := world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, "queue", automationmodel.AutomationRuleInput{
		Name: "定时交接", InstallationID: installationID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{TypeID: "delivery", EventType: "automation.collection_scheduled", Collection: &automationmodel.AutomationCollectionSchedule{
			Frequency: "day", Every: 1, StartDate: time.Now().UTC().AddDate(0, 0, 2).Format(time.DateOnly), LocalTime: "08:00", TimeZone: "UTC",
		}},
		Conditions: []automationmodel.AutomationCondition{{Property: "assignee", Operator: "is_empty"}},
		Actions: []automationmodel.AutomationAction{
			{Kind: "set_assignees", Assignees: &automationmodel.AutomationAssignees{Kind: "members", MemberIDs: []string{"zhou"}, Mode: "add"}},
			{Kind: "send_notification", Recipients: []automationmodel.AutomationNotificationRecipient{{Kind: "record_assignees"}},
				NotificationTemplate: &notificationmodel.NotificationTemplate{Title: "请处理"}},
		},
	})
	must(t, err)
	result, err := world.Automation.PreviewAutomationCollection(ctx, automationActor(admin), project.ID, rule.ID, &rule.Revision)
	must(t, err)
	if len(result.Samples) != 1 || result.Samples[0].RecordID != item.ID || len(result.Samples[0].Steps) != 2 ||
		result.Samples[0].Steps[0].Status != "would_apply" || len(result.Samples[0].RecipientResolution) != 1 ||
		!slices.Equal(result.Samples[0].RecipientResolution[0].MemberIDs, []string{"zhou"}) {
		t.Fatalf("collection preview ignored the assignment: %+v", result.Samples)
	}
}

func TestAutomationAssignmentConcurrentEditOnPostgres(t *testing.T) {
	ctx := t.Context()
	world, admin, project, credential := assignmentProject(t)
	installationID := credential.Installation.ID
	grantAssignment(t, world, admin, project.ID, installationID, true)
	rule, err := world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, "guarded", automationmodel.AutomationRuleInput{
		Name: "仅指派空缺", InstallationID: installationID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{TypeID: "delivery", EventType: "work_item.created"},
		Action: automationmodel.AutomationAction{Kind: "set_assignees", Assignees: &automationmodel.AutomationAssignees{
			Kind: "members", MemberIDs: []string{"lin"}, Mode: "replace", OnlyIfUnassigned: true,
		}},
	})
	must(t, err)
	item, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID,
		workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "并发指派"}, "")
	must(t, err)
	edited := make(chan error, 1)
	go func() {
		_, err := world.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, item.ID, workitemtx.UpdateRecordTxInput{
			Revision: item.Revision, AssigneeIDs: []string{"chen"},
		})
		edited <- err
	}()
	_, workerErr := world.Automation.RunNextAutomation(ctx)
	editErr := <-edited
	must(t, workerErr)
	drainAutomation(t, ctx, world)
	current, err := world.WorkItems.Record(ctx, workItemActor(admin), project.ID, item.ID)
	must(t, err)
	runs, err := world.Automation.ListAutomationRuns(ctx, automationActor(admin), project.ID, rule.ID, automationmodel.RecordPageQuery{})
	must(t, err)
	if current.Revision != item.Revision+1 || len(runs.Items) != 1 || len(runs.Items[0].Steps) != 1 {
		t.Fatalf("concurrent updates were not serialized: %+v, %+v", current, runs.Items)
	}
	step := runs.Items[0].Steps[0]
	if editErr == nil {
		if !slices.Equal(current.AssigneeIDs, []string{"chen"}) || step.Status != "skipped" || step.ReasonCode != "automation_already_assigned" {
			t.Fatalf("manual assignment was overwritten: %+v, %+v", current, step)
		}
	} else {
		requireDomainError(t, editErr, http.StatusConflict, "stale_revision")
		if !slices.Equal(current.AssigneeIDs, []string{"lin"}) || step.Status != "succeeded" {
			t.Fatalf("assignment winner did not commit: %+v, %+v", current, step)
		}
	}
}

package automation_test

import (
	"net/http"
	"slices"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestAutomationNotificationRecipientSelectorsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	operator := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	follower := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	const disabledMember = "lin"
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "通知收件人")
	must(t, err)
	definition := projectfixture.BatchWorkflowMigrationDefinition()
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActor(admin), configmodel.CreateProjectInput{
		Name: "通知收件人规则", SpaceID: space.ID}, definition)
	must(t, err)
	for _, id := range []string{operator.MemberID, follower.MemberID, disabledMember} {
		_, err := world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, id, "editor")
		must(t, err)
	}
	credential := installStatusAutomationApp(t, world, admin, project)

	const eventType = "work_item.updated"
	const noActorRule, explicitActorRule = "exclude-actor", "include-actor"
	rule := automationmodel.AutomationRuleInput{
		Name: "通知订阅和角色", InstallationID: credential.Installation.ID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{TypeID: "delivery", EventType: eventType},
		Actions: []automationmodel.AutomationAction{{Kind: "send_notification",
			Recipients: []automationmodel.AutomationNotificationRecipient{
				{Kind: "members", MemberIDs: []string{operator.MemberID, follower.MemberID, disabledMember, "not-a-project-member"}},
				{Kind: "roles", RoleIDs: []string{"lead", "qa"}},
				{Kind: "record_assignees"}, {Kind: "active_node_assignees"}, {Kind: "followers"}, {Kind: "creator"}},
			NotificationTemplate: &notificationmodel.NotificationTemplate{Title: "核实交付事项"}}},
	}
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, noActorRule, rule)
	must(t, err)
	rule.Actions[0].Recipients = append(slices.Clone(rule.Actions[0].Recipients), automationmodel.AutomationNotificationRecipient{Kind: "trigger_actor"})
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, explicitActorRule, rule)
	must(t, err)
	invalid := rule
	invalid.Trigger.EventType = "work_item.created"
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, "invalid-created-rule", invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_automation_definition")
	invalid.Trigger = automationmodel.AutomationTrigger{TypeID: "delivery", EventType: "work_item.date_reached",
		Deadline: &automationmodel.AutomationDeadline{Source: "planned_due_date", LocalTime: "09:00", TimeZone: "UTC"}}
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, "invalid-scheduled-rule", invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_automation_definition")

	item, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "初稿",
		AssigneeIDs:     []string{operator.MemberID, follower.MemberID},
		RoleAssignments: map[string][]string{"lead": {operator.MemberID}, "qa": {follower.MemberID}}}, "")
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO record_followers (tenant_id,project_id,record_id,member_id) VALUES ($1,$2,$3,$4)`,
		admin.TenantID, project.ID, item.ID, follower.MemberID)
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE tenant_members SET disabled_at=statement_timestamp() WHERE (tenant_id,id)=($1,$2)`,
		admin.TenantID, disabledMember)
	must(t, err)
	title := "修改后的交付项"
	item, err = world.WorkItems.UpdateRecord(ctx, workItemActor(operator), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision, Title: &title})
	must(t, err)
	eventID := statusAutomationEventID(t, db, admin, project, item, eventType)
	preview := func(ruleID string) map[string]automationmodel.AutomationNotificationRecipientResolution {
		t.Helper()
		result, err := world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, ruleID, automationmodel.AutomationPreviewInput{EventID: eventID})
		must(t, err)
		if result.Status != "would_apply" {
			t.Fatalf("recipient trial did not apply: %+v", result)
		}
		byKind := make(map[string]automationmodel.AutomationNotificationRecipientResolution)
		for _, resolution := range result.RecipientResolution {
			byKind[resolution.Kind] = resolution
		}
		return byKind
	}
	excluded := preview(noActorRule)
	if len(excluded) != 6 ||
		!slices.Equal(excluded["members"].MemberIDs, []string{follower.MemberID}) ||
		!slices.Equal(excluded["roles"].MemberIDs, []string{follower.MemberID}) ||
		!slices.Equal(excluded["record_assignees"].MemberIDs, []string{follower.MemberID}) ||
		!slices.Equal(excluded["followers"].MemberIDs, []string{follower.MemberID}) ||
		!slices.Equal(excluded["creator"].MemberIDs, []string{admin.MemberID}) {
		t.Fatalf("recipient trial lost one or more selector results: %+v", excluded)
	}
	skips := []automationmodel.AutomationNotificationRecipientSkip{
		{MemberID: disabledMember, ReasonCode: "member_disabled"},
		{MemberID: "not-a-project-member", ReasonCode: "not_project_member"},
		{MemberID: operator.MemberID, ReasonCode: "trigger_actor_excluded"},
	}
	if !slices.Equal(excluded["members"].Skipped, skips) ||
		!slices.Equal(excluded["active_node_assignees"].Skipped, skips[2:]) {
		t.Fatalf("recipient trial did not report eligibility and trigger-actor exclusion: %+v", excluded)
	}
	included := preview(explicitActorRule)
	if !slices.Equal(included["trigger_actor"].MemberIDs, []string{operator.MemberID}) ||
		!slices.Equal(included["active_node_assignees"].MemberIDs, []string{operator.MemberID}) {
		t.Fatalf("explicit actor selector did not include the triggering member: %+v", included)
	}
	drainAutomation(t, ctx, world)
	for _, expected := range []struct {
		id    string
		count int
	}{{admin.MemberID, 2}, {follower.MemberID, 2}, {operator.MemberID, 1}, {disabledMember, 0}} {
		var count int
		err := db.QueryRowContext(ctx, `SELECT count(*) FROM member_automation_notifications detail
			JOIN automation_runs run ON (run.tenant_id,run.project_id,run.id)=(detail.tenant_id,detail.project_id,detail.run_id)
			WHERE (run.tenant_id,run.project_id,run.source_record_id,detail.recipient_member_id)=($1,$2,$3,$4)`,
			admin.TenantID, project.ID, item.ID, expected.id).Scan(&count)
		must(t, err)
		if count != expected.count {
			t.Fatalf("member %q received %d notifications, want %d", expected.id, count, expected.count)
		}
	}
}

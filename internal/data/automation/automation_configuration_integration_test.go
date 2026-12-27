package automation_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"net/http"
	"reflect"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestAutomationRuleConfigurationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "自动化规则配置")
	must(t, err)
	draft := projectfixture.NodeFlowDefinition()
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "private-field", ReadRoleIDs: []string{"lead"}},
		configmodel.ProjectFieldBinding{FieldID: "approval-field", WriteRoleIDs: []string{"lead"}})
	draft.Types[0].WorkflowIDs = append(draft.Types[0].WorkflowIDs, "quick-review")
	draft.Types = append(draft.Types, configmodel.ProjectWorkItemType{ID: "participant-only", Key: "participant-only", Name: "参与者可见", Visibility: "participants"})
	draft.Fields = append(draft.Fields,
		configmodel.ProjectField{ID: "private-field", Key: "private-field", Name: "私有字段", Kind: "text"},
		configmodel.ProjectField{ID: "approval-field", Key: "approval-field", Name: "受控字段", Kind: "text"})
	draft.Workflows = append(draft.Workflows, configmodel.ProjectWorkflow{ID: "quick-review", Key: "quick-review", Name: "简易复核", InitialStatusID: "queued",
		Statuses:    []configmodel.WorkflowStatus{{ID: "queued", Name: "待复核", Category: "todo"}, {ID: "verified", Name: "已复核", Category: "done"}},
		Transitions: []configmodel.ProjectWorkflowTransition{{From: "queued", To: "verified"}}})
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActor(admin), configmodel.CreateProjectInput{Name: "自动化生效边界", SpaceID: space.ID}, draft)
	must(t, err)
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou", RequestID: "automation-acl"}
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, member.MemberID, "editor")
	must(t, err)
	_, err = world.Automation.ListAutomationRules(ctx, automationActor(member), project.ID)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	scopes := []string{"events:read", "work_items:read", "work_items:write"}
	install := func(name, role string, approved []string) string {
		t.Helper()
		app, err := world.OpenPlatform.CreateApplication(ctx, actorSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: name, Scopes: scopes})
		must(t, err)
		credential, err := world.OpenPlatform.InstallApplication(ctx, actorSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: approved})
		must(t, err)
		id := credential.Installation.ID
		_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, id, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: role, AutomationAssign: false})
		must(t, err)
		return id
	}
	full := install("可配置自动化", "editor", scopes)
	withoutEvents := install("缺少事件权限", "editor", scopes[1:])
	viewer := install("观察者应用", "viewer", scopes)
	ruleInput := func() automationmodel.AutomationRuleInput {
		return automationmodel.AutomationRuleInput{Name: "交付后写入字段", InstallationID: full,
			Trigger:    automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "delivery"},
			Conditions: []automationmodel.AutomationCondition{{FieldID: "extended", Operator: "eq", Value: json.RawMessage("true")}},
			Actions:    []automationmodel.AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"已标记"`)}}},
		}
	}
	const ruleID = "delivery-marking"
	for _, installation := range []string{withoutEvents, viewer} {
		input := ruleInput()
		input.InstallationID = installation
		_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, input)
		requireDomainError(t, err, http.StatusForbidden, "automation_authority_unavailable")
	}
	for _, tc := range []struct {
		name   string
		change func(*automationmodel.AutomationRuleInput)
	}{
		{"participants source", func(input *automationmodel.AutomationRuleInput) { input.Trigger.TypeID = "participant-only" }},
		{"restricted condition", func(input *automationmodel.AutomationRuleInput) {
			input.Conditions[0] = automationmodel.AutomationCondition{FieldID: "private-field", Operator: "eq", Value: json.RawMessage(`"secret"`)}
		}},
		{"wrong condition value kind", func(input *automationmodel.AutomationRuleInput) {
			input.Conditions[0].Value = json.RawMessage(`"true"`)
		}},
		{"restricted write", func(input *automationmodel.AutomationRuleInput) {
			input.Actions[0].Values["approval-field"] = json.RawMessage(`"approve"`)
		}},
		{"participants target", func(input *automationmodel.AutomationRuleInput) {
			input.Actions[0] = automationmodel.AutomationAction{Kind: "create_record", TypeID: "participant-only", Title: "仅参与者可见"}
		}},
		{"status on creation", func(input *automationmodel.AutomationRuleInput) { input.Trigger.StatusID = "verified" }},
		{"unknown status", func(input *automationmodel.AutomationRuleInput) {
			input.Trigger.EventType, input.Trigger.StatusID = "work_item.status_changed", "unavailable"
		}},
		{"node on status change", func(input *automationmodel.AutomationRuleInput) {
			input.Trigger.EventType, input.Trigger.NodeID = "work_item.status_changed", "build"
		}},
		{"node on another workflow", func(input *automationmodel.AutomationRuleInput) {
			input.Trigger.EventType, input.Trigger.NodeID, input.Trigger.WorkflowID = "work_item.node_completed", "build", "quick-review"
		}},
		{"restricted changed field", func(input *automationmodel.AutomationRuleInput) {
			input.Trigger.EventType, input.Trigger.FieldID = "work_item.updated", "private-field"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := ruleInput()
			tc.change(&input)
			_, err := world.Automation.PutAutomationRule(t.Context(), automationActor(admin), project.ID, ruleID, input)
			requireDomainError(t, err, http.StatusBadRequest, "invalid_automation_definition")
		})
	}
	rules, err := world.Automation.ListAutomationRules(ctx, automationActor(admin), project.ID)
	must(t, err)
	if len(rules) != 0 {
		t.Fatalf("invalid definitions left an automation rule: %+v", rules)
	}

	input := ruleInput()
	initial, err := world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, input)
	must(t, err)
	if initial.Revision != 1 || initial.Enabled || initial.ProjectID != project.ID || initial.UpdatedAt.IsZero() {
		t.Fatalf("unexpected initial disabled definition: %+v", initial)
	}
	current, err := world.Definition.Config(ctx, definitionActor(admin), project.ID)
	must(t, err)
	_, err = world.Definition.PublishConfig(ctx, definitionActor(admin), project.ID, configmodel.ProjectContentInput{Revision: current.Revision, Modules: current.Modules})
	must(t, err)
	var configurationEventID string
	must(t, db.QueryRowContext(ctx, `SELECT event_id FROM event_outbox
		WHERE (tenant_id, project_id) = ($1, $2) AND event_type = 'project.config_published' AND customer_payload IS NOT NULL`,
		admin.TenantID, project.ID).Scan(&configurationEventID))
	_, err = world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, ruleID, automationmodel.AutomationPreviewInput{EventID: configurationEventID})
	requireDomainError(t, err, http.StatusNotFound, "automation_event_not_found")

	createEvent := func(title string) int64 {
		t.Helper()
		_, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: title}, "")
		must(t, err)
		var sequence int64
		must(t, db.QueryRowContext(ctx, `SELECT max(stream_sequence) FROM event_log_positions
			WHERE (tenant_id, scope_kind, scope_id) = ($1, 'project', $2)`,
			admin.TenantID, project.ID).Scan(&sequence))
		return sequence
	}
	readRevision := func(revision int64, expectedEnabled bool, expectedStart int64) int64 {
		t.Helper()
		var enabled bool
		var epoch, start int64
		var progress sql.NullInt64
		must(t, db.QueryRowContext(ctx, `SELECT r.enabled, r.authorization_id, r.start_position, progress.last_position
			FROM automation_rule_revisions r LEFT JOIN automation_rule_progress progress
			ON (progress.tenant_id, progress.project_id, progress.rule_id, progress.rule_revision) = (r.tenant_id, r.project_id, r.rule_id, r.revision)
			WHERE (r.tenant_id, r.project_id, r.rule_id, r.revision) = ($1,$2,$3,$4)`,
			admin.TenantID, project.ID, ruleID, revision).Scan(&enabled, &epoch, &start, &progress))
		if enabled != expectedEnabled || start != expectedStart || epoch < 1 || progress.Valid != enabled || (enabled && progress.Int64 != start) {
			t.Fatalf("revision %d: unexpected activation state enabled=%v epoch=%d start=%d progress=%+v", revision, enabled, epoch, start, progress)
		}
		return epoch
	}

	firstWatermark := createEvent("启用前交付事项")
	input.Enabled, input.ExpectedRevision = true, 1
	active, err := world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, input)
	must(t, err)
	if !active.Enabled || active.Revision != 2 {
		t.Fatalf("enabling did not publish revision 2: %+v", active)
	}
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, input)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	readRevision(1, false, 0)
	oldEpoch := readRevision(2, true, firstWatermark)
	secondWatermark := createEvent("启用后交付事项")
	if secondWatermark <= firstWatermark {
		t.Fatal("new project events did not follow the first activation watermark")
	}
	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, full, project.ID))
	input.ExpectedRevision = 2
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, input)
	requireDomainError(t, err, http.StatusForbidden, "automation_authority_unavailable")
	_, err = world.Automation.PauseAutomationRule(ctx, automationActor(admin), project.ID, ruleID, 1)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	paused, err := world.Automation.PauseAutomationRule(ctx, automationActor(admin), project.ID, ruleID, 2)
	must(t, err)
	if paused.Enabled || paused.Revision != 3 || paused.InstallationID != full || !reflect.DeepEqual(paused.Trigger, input.Trigger) {
		t.Fatalf("pausing lost the saved rule after grant revocation: %+v", paused)
	}
	paused, err = world.Automation.PauseAutomationRule(ctx, automationActor(admin), project.ID, ruleID, 3)
	must(t, err)
	if paused.Revision != 3 || readRevision(3, false, 0) != oldEpoch {
		t.Fatal("pausing a disabled revision advanced it or changed its grant epoch")
	}
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, full, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	input.ExpectedRevision = paused.Revision
	input.Trigger.EventType, input.Trigger.StatusID = "work_item.status_changed", "verified"
	reenabled, err := world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, input)
	must(t, err)
	if readRevision(4, true, secondWatermark) == oldEpoch || reenabled.Trigger.StatusID != "verified" {
		t.Fatalf("reactivation did not bind new grant epoch and alternate workflow status: %+v", reenabled)
	}
	input.ExpectedRevision, input.Enabled = reenabled.Revision, false
	input.Trigger = automationmodel.AutomationTrigger{EventType: "work_item.node_completed", TypeID: "delivery", NodeID: "build", WorkflowID: "delivery-flow"}
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, input)
	must(t, err)
	stored, err := world.Automation.GetAutomationRule(ctx, automationActor(admin), project.ID, ruleID)
	must(t, err)
	if stored.Revision != 5 || !reflect.DeepEqual(stored.Trigger, input.Trigger) || stored.Enabled {
		t.Fatalf("latest rule did not keep configured node selector: %+v", stored)
	}

	template, err := projectfixture.CaptureTemplate(ctx, world.Definition, definitionActor(admin), configmodel.CreateTemplateInput{Name: "采集自动化配置", ProjectID: project.ID})
	must(t, err)
	published, err := world.Definition.TemplateRelease(ctx, definitionActor(admin), template.ID, template.Revision)
	must(t, err)
	presets := published.Configuration.AutomationTemplates
	if len(presets) != 1 || presets[0].ID != ruleID || !reflect.DeepEqual(presets[0].Trigger, input.Trigger) ||
		len(presets[0].Actions) != 1 || string(presets[0].Actions[0].Values["evidence"]) != `"已标记"` || len(presets[0].Conditions) != 1 {
		t.Fatalf("native rule was not captured as a portable preset: %+v", presets)
	}
	raw, err := json.Marshal(presets[0])
	must(t, err)
	for _, forbidden := range []string{full, `"installationId"`, `"enabled"`, `"revision"`, `"updatedAt"`} {
		if bytes.Contains(raw, []byte(forbidden)) {
			t.Fatalf("portable preset leaked runtime configuration: %s", raw)
		}
	}
}

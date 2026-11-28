package store_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseAutomationRuleConfiguration(t *testing.T, db *sql.DB, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := repo.CreateSpace(ctx, admin, "自动化规则配置")
	must(t, err)
	draft := nodeFlowConfiguration()
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings,
		store.SpaceFieldBinding{FieldID: "private-field", ReadRoleIDs: []string{"lead"}},
		store.SpaceFieldBinding{FieldID: "approval-field", WriteRoleIDs: []string{"lead"}})
	draft.Types[0].WorkflowIDs = append(draft.Types[0].WorkflowIDs, "quick-review")
	draft.Types = append(draft.Types, store.SpaceType{ID: "participant-only", Key: "participant-only", Name: "参与者可见", Visibility: "participants"})
	draft.Fields = append(draft.Fields,
		store.SpaceField{ID: "private-field", Key: "private-field", Name: "私有字段", Kind: "text"},
		store.SpaceField{ID: "approval-field", Key: "approval-field", Name: "受控字段", Kind: "text"})
	draft.Workflows = append(draft.Workflows, store.SpaceWorkflow{ID: "quick-review", Key: "quick-review", Name: "简易复核", InitialStatusID: "queued",
		Statuses:    []store.WorkflowStatus{{ID: "queued", Name: "待复核", Category: "todo"}, {ID: "verified", Name: "已复核", Category: "done"}},
		Transitions: []store.SpaceWorkflowTransition{{From: "queued", To: "verified"}}})
	release := publishAccessPolicyRelease(t, repo, admin, space.ID, draft)
	project, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{Name: "自动化生效边界", SpaceID: space.ID, SpaceReleaseRevision: release.Revision})
	must(t, err)
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou", RequestID: "automation-acl"}
	_, err = repo.SetProjectMember(ctx, admin, project.ID, member.MemberID, "editor")
	must(t, err)
	_, err = repo.ListAutomationRules(ctx, member, project.ID)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	must(t, repo.GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	scopes := []string{"events:read", "work_items:read", "work_items:write"}
	install := func(name, role string, approved []string) string {
		t.Helper()
		app, err := repo.CreateApplication(ctx, admin, store.CreateApplicationInput{Name: name, Scopes: scopes})
		must(t, err)
		credential, err := repo.InstallApplication(ctx, admin, store.InstallApplicationInput{ApplicationID: app.ID, Scopes: approved})
		must(t, err)
		id := credential.Installation.ID
		_, err = repo.SetApplicationProjectGrant(ctx, admin, id, project.ID, role)
		must(t, err)
		return id
	}
	full := install("可配置自动化", "editor", scopes)
	withoutEvents := install("缺少事件权限", "editor", scopes[1:])
	viewer := install("观察者应用", "viewer", scopes)
	ruleInput := func() store.AutomationRuleInput {
		return store.AutomationRuleInput{Name: "交付后写入字段", InstallationID: full,
			Trigger:    store.AutomationTrigger{EventType: "work_item.created", TypeID: "delivery"},
			Conditions: []store.AutomationCondition{{FieldID: "extended", Equals: json.RawMessage("true")}},
			Action:     store.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"已标记"`)}},
		}
	}
	const ruleID = "delivery-marking"
	for _, installation := range []string{withoutEvents, viewer} {
		input := ruleInput()
		input.InstallationID = installation
		_, err = repo.PutAutomationRule(ctx, admin, project.ID, ruleID, input)
		requireDomainError(t, err, http.StatusForbidden, "automation_authority_unavailable")
	}
	for _, tc := range []struct {
		name   string
		change func(*store.AutomationRuleInput)
	}{
		{"participants source", func(input *store.AutomationRuleInput) { input.Trigger.TypeID = "participant-only" }},
		{"restricted condition", func(input *store.AutomationRuleInput) {
			input.Conditions[0] = store.AutomationCondition{FieldID: "private-field", Equals: json.RawMessage(`"secret"`)}
		}},
		{"wrong condition value kind", func(input *store.AutomationRuleInput) { input.Conditions[0].Equals = json.RawMessage(`"true"`) }},
		{"restricted write", func(input *store.AutomationRuleInput) {
			input.Action.Values["approval-field"] = json.RawMessage(`"approve"`)
		}},
		{"participants target", func(input *store.AutomationRuleInput) {
			input.Action = store.AutomationAction{Kind: "create_record", TypeID: "participant-only", Title: "仅参与者可见"}
		}},
		{"status on creation", func(input *store.AutomationRuleInput) { input.Trigger.StatusID = "verified" }},
		{"unknown status", func(input *store.AutomationRuleInput) {
			input.Trigger.EventType, input.Trigger.StatusID = "work_item.status_changed", "unavailable"
		}},
		{"node on status change", func(input *store.AutomationRuleInput) {
			input.Trigger.EventType, input.Trigger.NodeID = "work_item.status_changed", "build"
		}},
		{"node on another workflow", func(input *store.AutomationRuleInput) {
			input.Trigger.EventType, input.Trigger.NodeID, input.Trigger.WorkflowID = "work_item.node_completed", "build", "quick-review"
		}},
		{"restricted changed field", func(input *store.AutomationRuleInput) {
			input.Trigger.EventType, input.Trigger.FieldID = "work_item.updated", "private-field"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := ruleInput()
			tc.change(&input)
			_, err := repo.PutAutomationRule(t.Context(), admin, project.ID, ruleID, input)
			requireDomainError(t, err, http.StatusBadRequest, "invalid_automation_definition")
		})
	}
	rules, err := repo.ListAutomationRules(ctx, admin, project.ID)
	must(t, err)
	if len(rules) != 0 {
		t.Fatalf("invalid definitions left an automation rule: %+v", rules)
	}

	input := ruleInput()
	initial, err := repo.PutAutomationRule(ctx, admin, project.ID, ruleID, input)
	must(t, err)
	if initial.Revision != 1 || initial.Enabled || initial.ProjectID != project.ID || initial.UpdatedAt.IsZero() {
		t.Fatalf("unexpected initial disabled definition: %+v", initial)
	}
	var configurationEventID string
	must(t, db.QueryRowContext(ctx, `SELECT event_id FROM event_outbox
		WHERE (tenant_id, project_id) = ($1, $2) AND event_type = 'project.space_release_adopted' AND customer_payload IS NOT NULL`,
		admin.TenantID, project.ID).Scan(&configurationEventID))
	_, err = repo.PreviewAutomationRule(ctx, admin, project.ID, ruleID, store.AutomationPreviewInput{EventID: configurationEventID})
	requireDomainError(t, err, http.StatusNotFound, "automation_event_not_found")

	createEvent := func(title string) int64 {
		t.Helper()
		_, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: title}, "")
		must(t, err)
		var position int64
		must(t, db.QueryRowContext(ctx, `SELECT max(position) FROM event_outbox WHERE (tenant_id, project_id) = ($1, $2)`,
			admin.TenantID, project.ID).Scan(&position))
		return position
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
	active, err := repo.PutAutomationRule(ctx, admin, project.ID, ruleID, input)
	must(t, err)
	if !active.Enabled || active.Revision != 2 {
		t.Fatalf("enabling did not publish revision 2: %+v", active)
	}
	_, err = repo.PutAutomationRule(ctx, admin, project.ID, ruleID, input)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	readRevision(1, false, 0)
	oldEpoch := readRevision(2, true, firstWatermark)
	secondWatermark := createEvent("启用后交付事项")
	if secondWatermark <= firstWatermark {
		t.Fatal("new project events did not follow the first activation watermark")
	}
	must(t, repo.RemoveApplicationProjectGrant(ctx, admin, full, project.ID))
	input.ExpectedRevision = 2
	_, err = repo.PutAutomationRule(ctx, admin, project.ID, ruleID, input)
	requireDomainError(t, err, http.StatusForbidden, "automation_authority_unavailable")
	_, err = repo.PauseAutomationRule(ctx, admin, project.ID, ruleID, 1)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	paused, err := repo.PauseAutomationRule(ctx, admin, project.ID, ruleID, 2)
	must(t, err)
	if paused.Enabled || paused.Revision != 3 || paused.InstallationID != full || !reflect.DeepEqual(paused.Trigger, input.Trigger) {
		t.Fatalf("pausing lost the saved rule after grant revocation: %+v", paused)
	}
	paused, err = repo.PauseAutomationRule(ctx, admin, project.ID, ruleID, 3)
	must(t, err)
	if paused.Revision != 3 || readRevision(3, false, 0) != oldEpoch {
		t.Fatal("pausing a disabled revision advanced it or changed its grant epoch")
	}
	_, err = repo.SetApplicationProjectGrant(ctx, admin, full, project.ID, "editor")
	must(t, err)
	input.ExpectedRevision = paused.Revision
	input.Trigger.EventType, input.Trigger.StatusID = "work_item.status_changed", "verified"
	reenabled, err := repo.PutAutomationRule(ctx, admin, project.ID, ruleID, input)
	must(t, err)
	if readRevision(4, true, secondWatermark) == oldEpoch || reenabled.Trigger.StatusID != "verified" {
		t.Fatalf("reactivation did not bind new grant epoch and alternate workflow status: %+v", reenabled)
	}
	input.ExpectedRevision, input.Enabled = reenabled.Revision, false
	input.Trigger = store.AutomationTrigger{EventType: "work_item.node_completed", TypeID: "delivery", NodeID: "build", WorkflowID: "delivery-flow"}
	_, err = repo.PutAutomationRule(ctx, admin, project.ID, ruleID, input)
	must(t, err)
	stored, err := repo.GetAutomationRule(ctx, admin, project.ID, ruleID)
	must(t, err)
	if stored.Revision != 5 || !reflect.DeepEqual(stored.Trigger, input.Trigger) || stored.Enabled {
		t.Fatalf("latest rule did not keep configured node selector: %+v", stored)
	}

	template, err := repo.CreateTemplate(ctx, admin, store.CreateTemplateInput{Name: "采集自动化配置", ProjectID: project.ID})
	must(t, err)
	published, err := repo.TemplateRelease(ctx, admin, template.ID, template.Revision)
	must(t, err)
	presets := published.Configuration.AutomationTemplates
	if len(presets) != 1 || presets[0].ID != ruleID || !reflect.DeepEqual(presets[0].Trigger, input.Trigger) ||
		string(presets[0].Action.Values["evidence"]) != `"已标记"` || len(presets[0].Conditions) != 1 {
		t.Fatalf("native rule was not captured as a portable preset: %+v", presets)
	}
	raw, err := json.Marshal(presets[0])
	must(t, err)
	for _, forbidden := range []string{full, `"installationId"`, `"enabled"`, `"revision"`, `"updatedAt"`} {
		if bytes.Contains(raw, []byte(forbidden)) {
			t.Fatalf("portable preset leaked runtime configuration: %s", raw)
		}
	}
	copyOptions := store.TemplateSpaceCopyInput{Name: "复制自动化模板"}
	preview, err := repo.PreviewTemplateSpaceCopy(ctx, admin, template.ID, template.Revision, copyOptions)
	must(t, err)
	if preview.AutomationTemplates != 0 {
		t.Fatalf("automations were included without explicit selection: %+v", preview)
	}
	copyOptions.TemplateParts = &[]string{"automationTemplates"}
	preview, err = repo.PreviewTemplateSpaceCopy(ctx, admin, template.ID, template.Revision, copyOptions)
	must(t, err)
	if preview.AutomationTemplates != 1 {
		t.Fatalf("selected automation preset was omitted from copy preview: %+v", preview)
	}
	copied, err := repo.CopyTemplateToSpace(ctx, admin, template.ID, template.Revision, copyOptions, "")
	must(t, err)
	target, err := repo.TemplateRelease(ctx, admin, copied.Template.ID, copied.Template.Revision)
	must(t, err)
	targetPresets := target.Configuration.AutomationTemplates
	if len(targetPresets) != 1 || target.SpaceID == published.SpaceID || targetPresets[0].ID != ruleID || !reflect.DeepEqual(targetPresets[0].Trigger, input.Trigger) {
		t.Fatalf("selected automation preset was not preserved in copied template: %+v", targetPresets)
	}

	stale := ruleInput()
	stale.Trigger = store.AutomationTrigger{EventType: "work_item.status_changed", TypeID: "delivery", StatusID: "verified"}
	_, err = repo.PutAutomationRule(ctx, admin, project.ID, "removed-status", stale)
	must(t, err)
	draft.Revision = release.Configuration.Revision
	draft.Types[0].WorkflowIDs = draft.Types[0].WorkflowIDs[:len(draft.Types[0].WorkflowIDs)-1]
	draft.Workflows = draft.Workflows[:len(draft.Workflows)-1]
	updated := publishAccessPolicyRelease(t, repo, admin, space.ID, draft)
	_, err = repo.AdoptProjectSpaceRelease(ctx, admin, project.ID, 1, updated.Revision)
	must(t, err)
	recaptured, err := repo.CreateTemplate(ctx, admin, store.CreateTemplateInput{Name: "仅采集有效自动化配置", ProjectID: project.ID})
	must(t, err)
	current, err := repo.TemplateRelease(ctx, admin, recaptured.ID, recaptured.Revision)
	must(t, err)
	if rules := current.Configuration.AutomationTemplates; len(rules) != 1 || rules[0].ID != ruleID {
		t.Fatalf("recapture did not exclude the native rule referencing a removed status: %+v", rules)
	}
}

package store_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func TestProjectConfigurationAuditOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.NewTestAutomationStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "audit-request-hidden"}
	admin := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	foreign := permissionGroupFixture(t, db, repo, owner)
	project, err := createProjectInOwnSpace(repo, ctx, owner, store.CreateProjectInput{Name: "项目配置历史"})
	must(t, err)
	other, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(owner), store.CreateProjectInput{Name: "同一空间的其他项目", SpaceID: project.SpaceID})
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, admin.MemberID, "admin")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	draft, err := definitionServiceForTest(repo).SaveProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, store.SaveProjectDefinitionDraftInput{
		BaseProjectRevision: 1, Configuration: nodeFlowConfiguration(),
	})
	must(t, err)
	config, err := definitionServiceForTest(repo).PublishProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, store.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
	must(t, err)
	record, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "不进入配置日志的业务事项",
		RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "developer": {owner.MemberID}, "qa": {owner.MemberID}},
	}, "")
	must(t, err)
	private, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(owner), project.ID, store.ViewInput{Name: "个人视图", Visibility: "private", Mode: "list"})
	must(t, err)
	shared, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(owner), project.ID, store.ViewInput{Name: "共享视图", Visibility: "shared", Mode: "list"})
	must(t, err)
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), store.CreateTemplateInput{ProjectID: project.ID, Name: "从项目另存"})
	must(t, err)

	read := func(actor store.Principal, projectID string, query definitionfixture.ProjectConfigurationAuditQuery) definitionfixture.ProjectConfigurationAuditPage {
		t.Helper()
		page, err := definitionServiceForTest(repo).ProjectConfigurationAudit(ctx, definitionActorForTest(actor), projectID, query)
		must(t, err)
		return page
	}
	event := func(actor store.Principal, eventType string) definitionfixture.ProjectConfigurationAuditEntry {
		t.Helper()
		page := read(actor, project.ID, definitionfixture.ProjectConfigurationAuditQuery{EventType: eventType})
		if len(page.Items) != 1 {
			t.Fatalf("expected one %s event: %+v", eventType, page)
		}
		return page.Items[0]
	}
	jsonText := func(value any) string {
		t.Helper()
		body, err := json.Marshal(value)
		must(t, err)
		return string(body)
	}
	configuration := event(owner, "project.config_published")
	if configuration.Actor.Kind != "member" || configuration.Actor.MemberID != admin.MemberID || configuration.Actor.Name == "" ||
		configuration.Resource.Type != "project_config" || configuration.Resource.Revision != config.Revision {
		t.Fatalf("publication lost actor or configuration revision: %+v", configuration)
	}
	summary := jsonText(read(owner, project.ID, definitionfixture.ProjectConfigurationAuditQuery{}))
	for _, hidden := range []string{record.ID, private.ID, template.ID, owner.RequestID, `"details"`} {
		if strings.Contains(summary, hidden) {
			t.Fatalf("project configuration summary exposed %q", hidden)
		}
	}
	if actual := event(owner, "project.view_created"); actual.Resource.ID != shared.ID {
		t.Fatalf("expected the shared view only: %+v", actual)
	}
	capture := event(admin, "project.template_created")
	captureDetail, err := definitionServiceForTest(repo).ProjectConfigurationAuditEvent(ctx, definitionActorForTest(admin), project.ID, capture.ID)
	must(t, err)
	if capture.Resource.Type != "project" || capture.Resource.ID != project.ID || strings.Contains(jsonText(captureDetail), template.ID) {
		t.Fatalf("capture disclosed the template identity: %+v", captureDetail)
	}
	_, err = definitionServiceForTest(repo).ProjectConfigurationAuditEvent(ctx, definitionActorForTest(owner), other.ID, configuration.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_configuration_audit_event_not_found")
	var workItemEvent string
	err = db.QueryRowContext(ctx, `SELECT id FROM audit_events WHERE project_id=$1 AND resource_id=$2 AND event_type='work_item.created'`,
		project.ID, record.ID).Scan(&workItemEvent)
	must(t, err)
	_, err = definitionServiceForTest(repo).ProjectConfigurationAuditEvent(ctx, definitionActorForTest(owner), project.ID, workItemEvent)
	requireDomainError(t, err, http.StatusNotFound, "project_configuration_audit_event_not_found")
	for _, subject := range []struct {
		actor  store.Principal
		status int
	}{{editor, http.StatusForbidden}, {foreign, http.StatusNotFound}, {store.Principal{TenantID: owner.TenantID, AppID: "application"}, http.StatusForbidden}} {
		_, err := definitionServiceForTest(repo).ProjectConfigurationAudit(ctx, definitionActorForTest(subject.actor), project.ID, definitionfixture.ProjectConfigurationAuditQuery{})
		requireStatus(t, err, subject.status)
	}
	first := read(admin, project.ID, definitionfixture.ProjectConfigurationAuditQuery{Limit: 1})
	if len(first.Items) != 1 || first.NextCursor == "" {
		t.Fatalf("expected a paginated audit list: %+v", first)
	}
	_, err = definitionServiceForTest(repo).ProjectConfigurationAudit(ctx, definitionActorForTest(owner), project.ID, definitionfixture.ProjectConfigurationAuditQuery{Cursor: first.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = definitionServiceForTest(repo).ProjectConfigurationAudit(ctx, definitionActorForTest(admin), project.ID, definitionfixture.ProjectConfigurationAuditQuery{Cursor: first.NextCursor, ActorMemberID: owner.MemberID})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	when := time.Date(2024, 2, 3, 4, 5, 6, 0, time.UTC)
	_, err = db.ExecContext(ctx, `INSERT INTO audit_events
		(id,tenant_id,project_id,actor_member_id,request_id,event_type,resource_type,resource_id,details,occurred_at)
		VALUES ('project-tie-a',$1,$2,$3,'private-a','project.config_published','project_config',$2,'{}',$4),
		       ('project-tie-b',$1,$2,$3,'private-b','project.config_published','project_config',$2,'{}',$4),
		       ('project-wrong-kind',$1,$2,$3,'private-c','project.config_published','work_item',$2,'{}',$4)`,
		owner.TenantID, project.ID, owner.MemberID, when)
	must(t, err)
	end := when.Add(time.Second)
	query := definitionfixture.ProjectConfigurationAuditQuery{Limit: 1, From: &when, To: &end, ActorMemberID: owner.MemberID}
	page := read(owner, project.ID, query)
	query.Cursor = page.NextCursor
	next := read(owner, project.ID, query)
	if len(page.Items) != 1 || page.Items[0].ID != "project-tie-b" || len(next.Items) != 1 || next.Items[0].ID != "project-tie-a" || next.NextCursor != "" {
		t.Fatalf("configuration pagination skipped or duplicated matching events: %+v %+v", page, next)
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, admin.MemberID, "viewer")
	must(t, err)
	_, err = definitionServiceForTest(repo).ProjectConfigurationAudit(ctx, definitionActorForTest(admin), project.ID, definitionfixture.ProjectConfigurationAuditQuery{Cursor: first.NextCursor})
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = definitionServiceForTest(repo).ProjectConfigurationAuditEvent(ctx, definitionActorForTest(admin), project.ID, capture.ID)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")

	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	scopes := []string{"events:read", "work_items:read", "work_items:write"}
	app, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.CreateApplicationInput{Name: "配置审计规则执行应用", Scopes: scopes})
	must(t, err)
	credential, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, credential.Installation.ID, project.ID, "editor")
	must(t, err)
	input := store.AutomationRuleInput{Name: "交付后写入", InstallationID: credential.Installation.ID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: "work_item.created", TypeID: "delivery"},
		Action:  store.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"rule-private-content"`)}},
	}
	rule, err := store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(owner), project.ID, "project-audit-rule", input)
	must(t, err)
	input.ExpectedRevision, input.Name = rule.Revision, "更新规则"
	rule, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(owner), project.ID, rule.ID, input)
	must(t, err)
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT reject_test_rule_pause CHECK (event_type <> 'automation.rule_paused')`)
	must(t, err)
	if _, err = store.AutomationServiceForTest(repo).PauseAutomationRule(ctx, store.AutomationActorForTest(owner), project.ID, rule.ID, rule.Revision); err == nil {
		t.Fatal("pausing succeeded when its audit write failed")
	}
	unchanged, err := store.AutomationServiceForTest(repo).GetAutomationRule(ctx, store.AutomationActorForTest(owner), project.ID, rule.ID)
	must(t, err)
	if unchanged.Revision != rule.Revision || !unchanged.Enabled {
		t.Fatalf("audit failure committed rule changes: %+v", unchanged)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events DROP CONSTRAINT reject_test_rule_pause`)
	must(t, err)
	paused, err := store.AutomationServiceForTest(repo).PauseAutomationRule(ctx, store.AutomationActorForTest(owner), project.ID, rule.ID, rule.Revision)
	must(t, err)
	_, err = store.AutomationServiceForTest(repo).PauseAutomationRule(ctx, store.AutomationActorForTest(owner), project.ID, rule.ID, paused.Revision)
	must(t, err)
	for _, eventType := range []string{"automation.rule_created", "automation.rule_updated", "automation.rule_paused"} {
		item := event(owner, eventType)
		var customerVisible bool
		err = db.QueryRowContext(ctx, `SELECT customer_visible FROM event_outbox WHERE event_id=$1`, item.ID).Scan(&customerVisible)
		must(t, err)
		if item.Resource.ID != rule.ID || customerVisible {
			t.Fatalf("expected an internal rule audit for %s: %+v", eventType, item)
		}
		_, err = db.ExecContext(ctx, `DELETE FROM event_outbox WHERE event_id=$1`, item.ID)
		must(t, err)
		detail, err := definitionServiceForTest(repo).ProjectConfigurationAuditEvent(ctx, definitionActorForTest(owner), project.ID, item.ID)
		must(t, err)
		projected := jsonText(detail)
		if detail.Details["enabled"] != (eventType != "automation.rule_paused") || strings.Contains(projected, credential.Installation.ID) ||
			strings.Contains(projected, "rule-private-content") {
			t.Fatalf("rule detail lost state or exposed private content: %s", projected)
		}
	}
}

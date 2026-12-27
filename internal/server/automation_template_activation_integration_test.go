package server_test

import (
	"bytes"
	"encoding/json"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectAutomationTemplateActivationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "自动化模板启用")
	must(t, err)
	project, err := world.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "自动化模板启用", SpaceID: space.ID, TemplateID: "software"})
	must(t, err)
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	preset := automationmodel.AutomationTemplate{ID: "collect-bugs", Name: "收集缺陷", ConditionMatch: "all",
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"},
		Actions: []automationmodel.AutomationAction{{Kind: "create_record", TypeID: "requirement", Title: "缺陷跟进需求"}}}
	config.AutomationTemplates = []automationmodel.AutomationTemplate{preset}
	config, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, admin), project.ID, projectContent(config))
	must(t, err)
	catalog, err := world.Automation.ListProjectAutomationTemplates(ctx, automationActorForAPITest(t, admin), project.ID)
	must(t, err)
	if catalog.ConfigRevision != config.Revision || len(catalog.Items) != 1 || catalog.Items[0].ID != preset.ID || catalog.Items[0].Rule != nil {
		t.Fatalf("expected dormant portable recipe: %+v", catalog)
	}

	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := []string{"events:read", "work_items:read", "work_items:write"}
	install := func(name, role string, approved []string) string {
		t.Helper()
		app, err := world.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: name, Scopes: scopes})
		must(t, err)
		credential, err := world.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: approved})
		must(t, err)
		id := credential.Installation.ID
		if role != "" {
			_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, id, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: role, AutomationAssign: false})
			must(t, err)
		}
		return id
	}
	executor := install("项目规则执行者", "editor", scopes)
	other := install("其他规则执行者", "editor", scopes)
	viewer := install("只读应用", "viewer", scopes)
	missingScope := install("缺少事件权限", "editor", scopes[1:])
	withoutGrant := install("未授权应用", "", scopes)
	executors, err := world.Automation.ListProjectAutomationExecutors(ctx, automationActorForAPITest(t, admin), project.ID)
	must(t, err)
	if len(executors) != 2 || !slices.Contains(executors, automationmodel.ProjectAutomationExecutor{ID: executor, Name: "项目规则执行者"}) ||
		!slices.Contains(executors, automationmodel.ProjectAutomationExecutor{ID: other, Name: "其他规则执行者"}) {
		t.Fatalf("incorrect eligible app list: %+v", executors)
	}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou", RequestID: "automation-template-activation"}
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "editor")
	must(t, err)
	_, err = world.Automation.ListProjectAutomationTemplates(ctx, automationActorForAPITest(t, member), project.ID)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = world.Automation.ListProjectAutomationExecutors(ctx, automationActorForAPITest(t, member), project.ID)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	input := automationmodel.ActivateProjectAutomationTemplateInput{ExpectedConfigRevision: config.Revision, InstallationID: executor}
	_, err = world.Automation.ActivateProjectAutomationTemplate(ctx, automationActorForAPITest(t, member), project.ID, preset.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = world.Automation.ActivateProjectAutomationTemplate(ctx, automationActorForAPITest(t, admin), project.ID, "missing", input)
	requireDomainError(t, err, http.StatusNotFound, "automation_template_not_found")
	stale := input
	stale.ExpectedConfigRevision--
	_, err = world.Automation.ActivateProjectAutomationTemplate(ctx, automationActorForAPITest(t, admin), project.ID, preset.ID, stale)
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")
	for _, id := range []string{viewer, missingScope, withoutGrant} {
		noAccess := input
		noAccess.InstallationID = id
		_, err := world.Automation.ActivateProjectAutomationTemplate(ctx, automationActorForAPITest(t, admin), project.ID, preset.ID, noAccess)
		requireDomainError(t, err, http.StatusForbidden, "automation_authority_unavailable")
	}

	_, err = world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "启用前的缺陷"}, "")
	must(t, err)
	drainAutomation(t, ctx, world)
	rules, err := world.Automation.ListAutomationRules(ctx, automationActorForAPITest(t, admin), project.ID)
	must(t, err)
	if len(rules) != 0 {
		t.Fatalf("dormant recipe or rejected requests wrote a runtime rule: %+v", rules)
	}
	type activationResult struct {
		rule automationmodel.AutomationRule
		err  error
	}
	results := make(chan activationResult, 2)
	for range cap(results) {
		go func() {
			rule, err := world.Automation.ActivateProjectAutomationTemplate(ctx, automationActorForAPITest(t, admin), project.ID, preset.ID, input)
			results <- activationResult{rule: rule, err: err}
		}()
	}
	first, second := <-results, <-results
	must(t, first.err)
	must(t, second.err)
	if first.rule.ID == "" || first.rule.ID != second.rule.ID || first.rule.Revision != 1 || second.rule.Revision != 1 || !second.rule.Enabled ||
		first.rule.InstallationID != executor {
		t.Fatalf("activation did not converge to one enabled rule: %+v %+v", first.rule, second.rule)
	}
	rebind := input
	rebind.InstallationID = other
	_, err = world.Automation.ActivateProjectAutomationTemplate(ctx, automationActorForAPITest(t, admin), project.ID, preset.ID, rebind)
	requireDomainError(t, err, http.StatusConflict, "automation_template_already_activated")
	var activationEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id=$2
		AND event_type='automation.template_activated' AND NOT customer_visible AND customer_payload IS NULL AND payload #>> '{data,presetId}'=$3
		AND (payload #>> '{data,projectConfigRevision}')::bigint=$4 AND payload #>> '{data,installationId}'=$5
		AND payload #>> '{resource,id}'=$6`, admin.TenantID, project.ID, preset.ID, config.Revision, executor, first.rule.ID).Scan(&activationEvents))
	if activationEvents != 1 {
		t.Fatalf("expected one private activation event, got %d", activationEvents)
	}

	newBug, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "启用后的缺陷"}, "")
	must(t, err)
	drainAutomation(t, ctx, world)
	runs, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, first.rule.ID, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 1 || runs.Items[0].Status != "succeeded" || runs.Items[0].SourceRecordID != newBug.ID {
		t.Fatalf("worker must act only on events after activation: %+v", runs)
	}
	paused, err := world.Automation.PauseAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, first.rule.ID, first.rule.Revision)
	must(t, err)
	server := memberTestHandler(t, world, admin, api.Config{})
	request := func(method, route string, body []byte, status int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, "/open/v1/projects/"+project.ID+route, bytes.NewReader(body))
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		if response.Code != status {
			t.Fatalf("%s %s returned %d, want %d: %s", method, route, response.Code, status, response.Body)
		}
		return response.Body.Bytes()
	}
	activationRoute := "/automation-templates/" + preset.ID + ":activate"
	request(http.MethodPost, activationRoute, []byte(`{"expectedConfigRevision":2,"installationId":"bad","secret":"unexpected"}`), http.StatusBadRequest)
	body, err := json.Marshal(input)
	must(t, err)
	var replayed automationmodel.AutomationRule
	must(t, json.Unmarshal(request(http.MethodPost, activationRoute, body, http.StatusOK), &replayed))
	if replayed.ID != first.rule.ID || replayed.Enabled || replayed.Revision != paused.Revision {
		t.Fatalf("activation replay resumed or overwrote the paused rule: %+v", replayed)
	}
	must(t, json.Unmarshal(request(http.MethodGet, "/automation-templates", nil, http.StatusOK), &catalog))
	if catalog.ConfigRevision != config.Revision || len(catalog.Items) != 1 {
		t.Fatalf("expected one item at the current project revision: %+v", catalog)
	}
	item := catalog.Items[0]
	if item.Rule == nil || item.Rule.ID != first.rule.ID || item.Rule.Enabled || item.ActivatedFromConfigRevision != config.Revision {
		t.Fatalf("catalog lost the paused rule and its activation revision: %+v", item)
	}
	must(t, world.OpenPlatform.UninstallApplication(ctx, identityTestSubject(t, admin), admin.RequestID, executor))
	request(http.MethodPost, activationRoute, body, http.StatusForbidden)
	var available struct {
		Items []automationmodel.ProjectAutomationExecutor `json:"items"`
	}
	must(t, json.Unmarshal(request(http.MethodGet, "/automation-executors", nil, http.StatusOK), &available))
	if len(available.Items) != 1 || available.Items[0].ID != other {
		t.Fatalf("executor catalog retained a revoked application: %+v", available)
	}
}

package store_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func exerciseProjectAutomationTemplateActivation(t *testing.T, db *sql.DB, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "自动化模板启用", TemplateID: "software"})
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	preset := store.AutomationTemplate{ID: "collect-bugs", Name: "收集缺陷",
		Trigger: store.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"},
		Action:  store.AutomationAction{Kind: "create_record", TypeID: "requirement", Title: "缺陷跟进需求"}}
	config.AutomationTemplates = []store.AutomationTemplate{preset}
	config, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	catalog, err := store.AutomationServiceForTest(repo).ListProjectAutomationTemplates(ctx, store.AutomationActorForTest(admin), project.ID)
	must(t, err)
	if catalog.ConfigRevision != config.Revision || len(catalog.Items) != 1 || catalog.Items[0].ID != preset.ID || catalog.Items[0].Rule != nil {
		t.Fatalf("expected dormant portable recipe: %+v", catalog)
	}

	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := []string{store.ApplicationScopeEventsRead, store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	install := func(name, role string, approved []string) string {
		t.Helper()
		app, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: name, Scopes: scopes})
		must(t, err)
		credential, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: approved})
		must(t, err)
		id := credential.Installation.ID
		if role != "" {
			_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, id, project.ID, role)
			must(t, err)
		}
		return id
	}
	executor := install("项目规则执行者", "editor", scopes)
	other := install("其他规则执行者", "editor", scopes)
	viewer := install("只读应用", "viewer", scopes)
	missingScope := install("缺少事件权限", "editor", scopes[1:])
	withoutGrant := install("未授权应用", "", scopes)
	executors, err := store.AutomationServiceForTest(repo).ListProjectAutomationExecutors(ctx, store.AutomationActorForTest(admin), project.ID)
	must(t, err)
	if len(executors) != 2 || !slices.Contains(executors, automationkit.ProjectAutomationExecutor{ID: executor, Name: "项目规则执行者"}) ||
		!slices.Contains(executors, automationkit.ProjectAutomationExecutor{ID: other, Name: "其他规则执行者"}) {
		t.Fatalf("incorrect eligible app list: %+v", executors)
	}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou", RequestID: "automation-template-activation"}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
	must(t, err)
	_, err = store.AutomationServiceForTest(repo).ListProjectAutomationTemplates(ctx, store.AutomationActorForTest(member), project.ID)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = store.AutomationServiceForTest(repo).ListProjectAutomationExecutors(ctx, store.AutomationActorForTest(member), project.ID)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	input := automationkit.ActivateProjectAutomationTemplateInput{ExpectedConfigRevision: config.Revision, InstallationID: executor}
	_, err = store.AutomationServiceForTest(repo).ActivateProjectAutomationTemplate(ctx, store.AutomationActorForTest(member), project.ID, preset.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = store.AutomationServiceForTest(repo).ActivateProjectAutomationTemplate(ctx, store.AutomationActorForTest(admin), project.ID, "missing", input)
	requireDomainError(t, err, http.StatusNotFound, "automation_template_not_found")
	stale := input
	stale.ExpectedConfigRevision--
	_, err = store.AutomationServiceForTest(repo).ActivateProjectAutomationTemplate(ctx, store.AutomationActorForTest(admin), project.ID, preset.ID, stale)
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")
	for _, id := range []string{viewer, missingScope, withoutGrant} {
		noAccess := input
		noAccess.InstallationID = id
		_, err := store.AutomationServiceForTest(repo).ActivateProjectAutomationTemplate(ctx, store.AutomationActorForTest(admin), project.ID, preset.ID, noAccess)
		requireDomainError(t, err, http.StatusForbidden, "automation_authority_unavailable")
	}

	_, err = createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "bug", Title: "启用前的缺陷"}, "")
	must(t, err)
	drainAutomation(t, ctx, repo)
	rules, err := store.AutomationServiceForTest(repo).ListAutomationRules(ctx, store.AutomationActorForTest(admin), project.ID)
	must(t, err)
	if len(rules) != 0 {
		t.Fatalf("dormant recipe or rejected requests wrote a runtime rule: %+v", rules)
	}
	type activationResult struct {
		rule store.AutomationRule
		err  error
	}
	results := make(chan activationResult, 2)
	for range cap(results) {
		go func() {
			rule, err := store.AutomationServiceForTest(repo).ActivateProjectAutomationTemplate(ctx, store.AutomationActorForTest(admin), project.ID, preset.ID, input)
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
	_, err = store.AutomationServiceForTest(repo).ActivateProjectAutomationTemplate(ctx, store.AutomationActorForTest(admin), project.ID, preset.ID, rebind)
	requireDomainError(t, err, http.StatusConflict, "automation_template_already_activated")
	var activationEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id=$2
		AND event_type='automation.template_activated' AND NOT customer_visible AND customer_payload IS NULL AND payload #>> '{data,presetId}'=$3
		AND (payload #>> '{data,projectConfigRevision}')::bigint=$4 AND payload #>> '{data,installationId}'=$5
		AND payload #>> '{resource,id}'=$6`, admin.TenantID, project.ID, preset.ID, config.Revision, executor, first.rule.ID).Scan(&activationEvents))
	if activationEvents != 1 {
		t.Fatalf("expected one private activation event, got %d", activationEvents)
	}

	newBug, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "bug", Title: "启用后的缺陷"}, "")
	must(t, err)
	drainAutomation(t, ctx, repo)
	runs, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, first.rule.ID, automationkit.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 1 || runs.Items[0].Status != "succeeded" || runs.Items[0].SourceRecordID != newBug.ID {
		t.Fatalf("worker must act only on events after activation: %+v", runs)
	}
	paused, err := store.AutomationServiceForTest(repo).PauseAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, first.rule.ID, first.rule.Revision)
	must(t, err)
	server := memberAPI(t, repo, admin)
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
	var replayed store.AutomationRule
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
	must(t, openPlatformTestService(repo).UninstallApplication(ctx, openPlatformSubject(admin), admin.RequestID, executor))
	request(http.MethodPost, activationRoute, body, http.StatusForbidden)
	var available struct {
		Items []automationkit.ProjectAutomationExecutor `json:"items"`
	}
	must(t, json.Unmarshal(request(http.MethodGet, "/automation-executors", nil, http.StatusOK), &available))
	if len(available.Items) != 1 || available.Items[0].ID != other {
		t.Fatalf("executor catalog retained a revoked application: %+v", available)
	}
}

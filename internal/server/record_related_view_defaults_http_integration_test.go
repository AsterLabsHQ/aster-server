package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	workitemproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/workitem"
	identitydata "github.com/AsterLabsHQ/aster-server/internal/data/identity"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestRecordRelatedViewDefaultsHTTPOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	db := workItemConfigurationHTTPDB(t, ctx)
	identity := newIdentityTestService(db)
	tenant, err := identity.CreateTenant(ctx, identitydata.CreateTenantInput{
		Slug: "view-defaults", Name: "交付视图验收", OwnerLogin: "view-defaults-admin", OwnerName: "视图管理员",
	})
	if err != nil {
		t.Fatal(err)
	}
	authFor := func(memberID string) string {
		t.Helper()
		actor := testworld.Actor{TenantID: tenant.TenantID, MemberID: memberID}
		credential, err := identity.IssueMemberAccessToken(ctx, identityTestSubject(t, actor), memberID, identitybiz.IssueMemberAccessTokenInput{Name: "视图验收凭据"})
		if err != nil {
			t.Fatal(err)
		}
		return "Bearer " + credential.Token
	}
	admin := authFor(tenant.MemberID)
	handler := kratoshttp.NewServer(kratoshttp.Timeout(10 * time.Second))
	if err := api.Register(handler, tenantHTTPConfig(db, api.Config{
		Identity: identity, Definition: newDefinitionTestService(db, identity),
		OpenPlatform:  newOpenPlatformTestService(db),
		ViewsWrite:    newViewsTestService(db),
		WorkItemQuery: workitemproviders.NewWorkItemQueryReader(db),
		WorkItem:      newWorkItemTestService(db),
	}, identity)); err != nil {
		t.Fatal(err)
	}
	server := orgHTTPTestServer(t, handler, identity, tenant.TenantID)
	defer server.Close()
	h := configurationHTTP{t, ctx, server}
	reader := configurationHTTPDecode[identitybiz.TenantMember](h, http.MethodPost, "/open/v1/tenant/members", admin,
		identitybiz.CreateTenantMemberInput{Kind: "human", Name: "视图读者", Login: "view-defaults-reader"}, http.StatusCreated)
	member := authFor(reader.ID)
	collaborator := configurationHTTPDecode[identitybiz.TenantMember](h, http.MethodPost, "/open/v1/tenant/members", admin,
		identitybiz.CreateTenantMemberInput{Kind: "human", Name: "视图协作者", Login: "view-defaults-collaborator"}, http.StatusCreated)
	collaboratorAuth := authFor(collaborator.ID)

	const spaces, projects, templates = "/open/v1/spaces", "/open/v1/projects", "/open/v1/templates"
	space := configurationHTTPDecode[definitionmodel.Space](h, http.MethodPost, spaces, admin, map[string]string{"name": "交付空间"}, http.StatusCreated)
	project := configurationHTTPDecode[definitionmodel.Project](h, http.MethodPost, projects, admin,
		configmodel.CreateProjectInput{Name: "项目自有定义", SpaceID: space.ID}, http.StatusCreated)
	projectPath := projects + "/" + project.ID
	definitionDraft := h.definitionDraft(admin, project.ID)
	published := definitionDraft.save(relatedViewDefaultsHTTPConfiguration(0))
	definitionDraft.publish(published)
	assertRelatedViewDefaultsHTTPAuthoring(t, published.Configuration)
	capture := configurationHTTPDecode[configmodel.ProjectTemplateCapturePreview](h, http.MethodGet,
		projectPath+"/template-capture-preview", admin, nil, http.StatusOK)
	if capture.Definition == nil {
		t.Fatalf("capture did not supply the project definition: %+v", capture)
	}
	assertRelatedViewDefaultsHTTPAuthoring(t, *capture.Definition)
	template := configurationHTTPDecode[configmodel.Template](h, http.MethodPost, templates, admin,
		configmodel.CreateTemplateInput{ProjectID: project.ID, Name: "交付视图模板", DraftOnly: true,
			CapturePreviewHash: capture.PreviewHash}, http.StatusCreated)
	templatePath := templates + "/" + template.ID + "/draft"
	definition := configurationHTTPDecode[configmodel.ProjectTemplateDraft](h, http.MethodGet, templatePath, admin, nil, http.StatusOK)
	if definition.Definition == nil {
		t.Fatalf("captured template lacks its own definition: %+v", definition)
	}
	assertRelatedViewDefaultsHTTPAuthoring(t, *definition.Definition)
	version := configurationHTTPDecode[configmodel.ProjectTemplateRelease](h, http.MethodPost, templatePath+":publish", admin,
		map[string]int64{"draftRevision": definition.DraftRevision}, http.StatusOK)
	templateProject := configurationHTTPDecode[definitionmodel.Project](h, http.MethodPost, projects, admin,
		configmodel.CreateProjectInput{Name: "模板项目", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: version.Revision}, http.StatusCreated)

	type viewFixture struct {
		anchor, high, low, other workitembiz.WorkItemSnapshot
		anchorPath               string
	}
	seed := func(projectID string) viewFixture {
		t.Helper()
		path := projects + "/" + projectID
		h.request(http.MethodPut, path+"/members/"+reader.ID, admin, map[string]string{"role": "viewer"}, http.StatusOK)
		h.request(http.MethodPut, path+"/members/"+collaborator.ID, admin, map[string]string{"role": "editor"}, http.StatusOK)
		create := func(title, phase, lane, rank string, reviewed bool, assignments map[string][]string) workitembiz.WorkItemSnapshot {
			t.Helper()
			values := map[string]json.RawMessage{"phase": json.RawMessage(`"` + phase + `"`),
				"lane": json.RawMessage(`"` + lane + `"`), "rank": json.RawMessage(rank)}
			if reviewed {
				values["private-review"] = json.RawMessage(`"private-ready-marker"`)
			}
			return configurationHTTPDecode[workitembiz.WorkItemSnapshot](h, http.MethodPost, path+"/records", admin,
				workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: title, Values: values, RoleAssignments: assignments}, http.StatusCreated)
		}
		anchor := create("待处理锚点", "waiting", "b", "5", false, map[string][]string{"reviewer": {collaborator.ID}})
		low := create("A 组较低优先级", "ready", "a", "2", false, nil)
		other := create("B 组较高优先级", "ready", "b", "100", false, nil)
		high := create("A 组较高优先级", "ready", "a", "19", true, nil)
		return viewFixture{anchor: anchor, low: low, other: other, high: high, anchorPath: path + "/records/" + anchor.ID}
	}
	shared, independent := seed(project.ID), seed(templateProject.ID)
	const primaryView, privateView = "default-deliveries", "restricted-review"
	type defaultsPage = workitembiz.RecordRelatedViewPage
	assertPage := func(page defaultsPage, applied bool, ids ...string) {
		t.Helper()
		actual := make([]string, 0, len(page.Items))
		for _, row := range page.Items {
			actual = append(actual, row.RecordID)
		}
		if page.DefaultsApplied != applied || !slices.Equal(actual, ids) {
			t.Fatalf("unexpected default operations or item order: applied=%t, items=%v, want %t %v", page.DefaultsApplied, actual, applied, ids)
		}
	}
	for _, fixture := range []viewFixture{shared, independent} {
		root := fixture.anchorPath + "/related-views/"
		get := configurationHTTPDecode[defaultsPage](h, http.MethodGet, root+primaryView, member, nil, http.StatusOK)
		assertPage(get, true, fixture.high.ID, fixture.low.ID, fixture.other.ID)
		for i, label := range []string{"A", "A", "B"} {
			if get.Items[i].GroupLabel != label {
				t.Fatalf("configured grouping missing at row %d: %+v", i, get.Items[i])
			}
		}
		assertPage(configurationHTTPDecode[defaultsPage](h, http.MethodPost, root+primaryView+":query", member,
			workitemmodel.RecordRelatedViewQuery{}, http.StatusOK), true, fixture.high.ID, fixture.low.ID, fixture.other.ID)
		skip := configurationHTTPDecode[defaultsPage](h, http.MethodPost, root+primaryView+":query", member,
			workitemmodel.RecordRelatedViewQuery{SkipViewDefaults: true}, http.StatusOK)
		assertPage(skip, false, fixture.high.ID, fixture.other.ID, fixture.low.ID, fixture.anchor.ID)
		override := configurationHTTPDecode[defaultsPage](h, http.MethodPost, root+primaryView+":query", member,
			workitemmodel.RecordRelatedViewQuery{SortColumnID: "priority", SortDirection: "asc"}, http.StatusOK)
		assertPage(override, false, fixture.low.ID, fixture.anchor.ID, fixture.high.ID, fixture.other.ID)
		if slices.ContainsFunc(override.Items, func(item workitemdata.RecordRelatedViewItem) bool { return item.GroupKey != nil }) {
			t.Fatal("explicit sorting retained the authored default grouping")
		}

		privateRaw := h.request(http.MethodGet, root+privateView, member, nil, http.StatusOK)
		var privatePage defaultsPage
		if err := json.Unmarshal(privateRaw, &privatePage); err != nil {
			t.Fatal(err)
		}
		assertPage(privatePage, true)
		layoutRaw := h.request(http.MethodGet, fixture.anchorPath+"/detail-form", member, nil, http.StatusOK)
		for _, raw := range [][]byte{privateRaw, layoutRaw} {
			for _, hidden := range []string{`"defaultOperations"`, `"collaborators"`, `"private-review"`, `"private-ready-marker"`, `"内部评审映射"`} {
				if bytes.Contains(raw, []byte(hidden)) {
					t.Fatalf("runtime response disclosed protected configuration %s: %s", hidden, raw)
				}
			}
		}
		privateSkip := configurationHTTPDecode[defaultsPage](h, http.MethodPost, root+privateView+":query", member,
			workitemmodel.RecordRelatedViewQuery{SkipViewDefaults: true}, http.StatusOK)
		assertPage(privateSkip, false, fixture.high.ID, fixture.other.ID, fixture.low.ID, fixture.anchor.ID)
		if slices.ContainsFunc(privateSkip.Columns, func(column workitemmodel.RecordRelatedViewColumn) bool { return column.ID == "review" }) ||
			slices.ContainsFunc(privateSkip.OperationColumns, func(column workitemmodel.RecordRelatedViewColumn) bool { return column.ID == "review" }) {
			t.Fatalf("baseline bypass exposed the protected mapped column: %+v", privateSkip)
		}
		assertPage(configurationHTTPDecode[defaultsPage](h, http.MethodGet, root+privateView, admin, nil, http.StatusOK), true, fixture.high.ID)
	}

	viewPath := shared.anchorPath + "/related-views/" + primaryView
	templateViewPath := independent.anchorPath + "/related-views/" + primaryView
	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead}
	app := configurationHTTPDecode[openplatformbiz.Application](h, http.MethodPost, "/open/v1/applications", admin,
		openplatformbiz.CreateApplicationInput{Name: "交付视图读取应用", Visibility: "private", Scopes: scopes}, http.StatusCreated)
	installation := configurationHTTPDecode[openplatformbiz.ApplicationInstallationCredential](h, http.MethodPost, "/open/v1/application-installations", admin,
		openplatformbiz.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes}, http.StatusCreated)
	h.request(http.MethodPut, "/open/v1/application-installations/"+installation.Installation.ID+"/projects/"+project.ID,
		admin, map[string]string{"role": "viewer"}, http.StatusOK)
	basic := &http.Request{Header: make(http.Header)}
	basic.SetBasicAuth(installation.ClientID, installation.ClientSecret)
	appToken := configurationHTTPDecode[openplatformbiz.ApplicationAccessToken](h, http.MethodPost, "/oauth/token", basic.Header.Get("Authorization"),
		url.Values{"grant_type": {"client_credentials"}, "scope": {scopes[0]}}, http.StatusOK)
	resetSettings := assertRelatedViewSettingsHTTP(h, admin, member, collaboratorAuth, "Bearer "+appToken.AccessToken, viewPath,
		projectPath+"/records/"+shared.low.ID+"/related-views/"+primaryView, templateViewPath,
		[]string{shared.high.ID, shared.low.ID, shared.other.ID},
		[]string{shared.low.ID, shared.anchor.ID, shared.high.ID, shared.other.ID},
		[]string{shared.high.ID, shared.other.ID, shared.low.ID, shared.anchor.ID}, independent.high.ID)
	first := configurationHTTPDecode[defaultsPage](h, http.MethodGet, viewPath+"?limit=1", member, nil, http.StatusOK)
	assertPage(first, true, shared.high.ID)
	if first.NextCursor == "" {
		t.Fatal("default operations did not issue a continuation")
	}
	continuation := viewPath + "?cursor=" + url.QueryEscape(first.NextCursor)
	assertPage(configurationHTTPDecode[defaultsPage](h, http.MethodGet, continuation, member, nil, http.StatusOK), true, shared.low.ID, shared.other.ID)
	h.expectProblem(http.MethodPost, viewPath+":query", member, workitemmodel.RecordRelatedViewQuery{
		RecordPageQuery: viewsmodel.RecordPageQuery{Cursor: first.NextCursor}, SkipViewDefaults: true,
	}, http.StatusBadRequest, "invalid_cursor")

	changed := published.Configuration
	changed.Forms[0].DetailLayout.Tabs[0].RelatedViews[0].DefaultOperations.Filter.Value = json.RawMessage(`"待处理"`)
	changedDraft := definitionDraft.save(changed)
	assertPage(configurationHTTPDecode[defaultsPage](h, http.MethodGet, viewPath, member, nil, http.StatusOK), true, shared.high.ID, shared.low.ID, shared.other.ID)
	definitionDraft.publish(changedDraft)
	h.expectProblem(http.MethodGet, continuation, member, nil, http.StatusConflict, "stale_query_cursor")
	assertPage(configurationHTTPDecode[defaultsPage](h, http.MethodGet, viewPath, member, nil, http.StatusOK), true, shared.anchor.ID)
	h.expectProblem(http.MethodPut, viewPath+"/settings", collaboratorAuth, viewsmodel.RecordRelatedViewSettingsInput{
		ExpectedConfigRevision: resetSettings.ConfigRevision, ExpectedFormID: resetSettings.FormID,
		ExpectedRevision: resetSettings.Revision, ResetToDefaults: true,
	}, http.StatusConflict, "stale_config_revision")
	assertPage(configurationHTTPDecode[defaultsPage](h, http.MethodGet, templateViewPath, member, nil, http.StatusOK),
		true, independent.high.ID, independent.low.ID, independent.other.ID)
	assertRelatedViewSettingsWritesHTTP(h, admin, collaboratorAuth, projectPath, project.ID, shared.anchor)
}

func assertRelatedViewSettingsHTTP(h configurationHTTP, admin, member, collaborator, application, path, sibling, template string,
	defaults, ascending, baseline []string, templateReviewedID string,
) viewsmodel.RecordRelatedViewSettings {
	h.t.Helper()
	get := func(path, auth string) viewsmodel.RecordRelatedViewSettings {
		h.t.Helper()
		return configurationHTTPDecode[viewsmodel.RecordRelatedViewSettings](h, http.MethodGet, path+"/settings", auth, nil, http.StatusOK)
	}
	set := func(path, auth string, settings viewsmodel.RecordRelatedViewSettings, operations *viewsmodel.RecordRelatedViewOperations) viewsmodel.RecordRelatedViewSettings {
		h.t.Helper()
		return configurationHTTPDecode[viewsmodel.RecordRelatedViewSettings](h, http.MethodPut, path+"/settings", auth, viewsmodel.RecordRelatedViewSettingsInput{
			ExpectedConfigRevision: settings.ConfigRevision, ExpectedFormID: settings.FormID, ExpectedRevision: settings.Revision,
			Operations: operations, ResetToDefaults: operations == nil,
		}, http.StatusOK)
	}
	assertRuntime := func(page workitembiz.RecordRelatedViewPage, settingsApplied, defaultsApplied bool, ids ...string) {
		h.t.Helper()
		actual := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			actual = append(actual, item.RecordID)
		}
		if page.SettingsApplied != settingsApplied || page.DefaultsApplied != defaultsApplied || !slices.Equal(actual, ids) {
			h.t.Fatalf("unexpected effective settings, defaults or item order: settings=%t defaults=%t items=%v", page.SettingsApplied, page.DefaultsApplied, actual)
		}
	}
	read := func(path, auth string) workitembiz.RecordRelatedViewPage {
		return configurationHTTPDecode[workitembiz.RecordRelatedViewPage](h, http.MethodGet, path, auth, nil, http.StatusOK)
	}
	query := func(input workitemmodel.RecordRelatedViewQuery) workitembiz.RecordRelatedViewPage {
		return configurationHTTPDecode[workitembiz.RecordRelatedViewPage](h, http.MethodPost, path+":query", member, input, http.StatusOK)
	}
	initial := get(path, collaborator)
	if initial.ViewID != "default-deliveries" || initial.FormID != "delivery-detail" || initial.ConfigRevision < 1 ||
		!initial.CanEdit || initial.HasOverride || initial.Operations != nil {
		h.t.Fatalf("anchor role cannot manage unset settings: %+v", initial)
	}
	if viewer := get(path, member); viewer.CanEdit || viewer.HasOverride || viewer.Operations != nil {
		h.t.Fatalf("viewer received edit rights or private settings metadata: %+v", viewer)
	}
	if peer := get(sibling, collaborator); peer.CanEdit || peer.HasOverride {
		h.t.Fatalf("anchor role unexpectedly granted edit rights on another record: %+v", peer)
	}
	templateInitial := get(template, collaborator)
	if !templateInitial.CanEdit || templateInitial.HasOverride || templateInitial.Operations != nil {
		h.t.Fatalf("independent template lost selected roles or had an unexpected override: %+v", templateInitial)
	}
	operations := &viewsmodel.RecordRelatedViewOperations{SortColumnID: "priority", SortDirection: "asc"}
	newSettings := viewsmodel.RecordRelatedViewSettingsInput{
		ExpectedConfigRevision: initial.ConfigRevision, ExpectedFormID: initial.FormID, ExpectedRevision: initial.Revision,
		Operations: operations,
	}
	h.expectProblem(http.MethodPut, path+"/settings", member, newSettings, http.StatusForbidden, "related_view_settings_forbidden")
	h.expectProblem(http.MethodGet, path+"/settings", application, nil, http.StatusForbidden, "application_operation_forbidden")
	h.expectProblem(http.MethodPut, path+"/settings", application, newSettings, http.StatusForbidden, "application_operation_forbidden")
	wrongForm := newSettings
	wrongForm.ExpectedFormID = "other-form"
	h.expectProblem(http.MethodPut, path+"/settings", collaborator, wrongForm, http.StatusConflict, "stale_related_view_settings")
	saved := set(path, collaborator, initial, operations)
	if saved.Revision <= initial.Revision || !saved.CanEdit || !saved.HasOverride || saved.Operations == nil || saved.Operations.SortDirection != "asc" {
		h.t.Fatalf("collaborator save did not expose the readable override: %+v", saved)
	}
	h.expectProblem(http.MethodPut, path+"/settings", collaborator, newSettings, http.StatusConflict, "stale_related_view_settings")
	if viewer := get(path, member); viewer.CanEdit || !viewer.HasOverride || viewer.Operations != nil || viewer.Revision != saved.Revision {
		h.t.Fatalf("viewer should see the shared state without raw operations: %+v", viewer)
	}
	page := read(path, member)
	assertRuntime(page, true, false, ascending...)
	assertRuntime(read(path, application), true, false, ascending...)
	if page.SettingsRevision != saved.Revision || get(sibling, collaborator).HasOverride || get(template, collaborator).HasOverride {
		h.t.Fatalf("override was not anchored to this work item and project: %+v", page)
	}
	first := read(path+"?limit=1", member)
	assertRuntime(first, true, false, ascending[0])
	if first.NextCursor == "" {
		h.t.Fatal("saved settings did not issue a continuation")
	}
	continuation := path + "?cursor=" + url.QueryEscape(first.NextCursor)
	assertRuntime(read(continuation, member), true, false, ascending[1:]...)
	assertRuntime(query(workitemmodel.RecordRelatedViewQuery{SkipViewDefaults: true}), false, false, baseline...)
	descending := slices.Clone(ascending)
	slices.Reverse(descending)
	assertRuntime(query(workitemmodel.RecordRelatedViewQuery{SortColumnID: "priority", SortDirection: "desc"}), false, false, descending...)
	if current := get(path, collaborator); current.Revision != saved.Revision || current.Operations == nil || current.Operations.SortDirection != "asc" {
		h.t.Fatalf("temporary query changed saved settings: %+v", current)
	}

	protected := &viewsmodel.RecordRelatedViewOperations{Filter: &viewsmodel.RecordQueryFilter{
		FieldID: "review", Operator: "eq", Value: json.RawMessage(`"private-ready-marker"`),
	}}
	h.expectProblem(http.MethodPut, path+"/settings", collaborator, viewsmodel.RecordRelatedViewSettingsInput{
		ExpectedConfigRevision: saved.ConfigRevision, ExpectedFormID: saved.FormID, ExpectedRevision: saved.Revision, Operations: protected,
	}, http.StatusBadRequest, "invalid_related_view_column")
	templateSaved := set(template, admin, templateInitial, protected)
	if hidden := get(template, collaborator); !hidden.CanEdit || !hidden.HasOverride || hidden.Operations != nil {
		h.t.Fatalf("selected editor read protected settings operands: %+v", hidden)
	}
	assertRuntime(read(template, collaborator), true, false)
	assertRuntime(read(template, admin), true, false, templateReviewedID)
	set(template, admin, templateSaved, nil)

	updated := set(path, collaborator, saved, &viewsmodel.RecordRelatedViewOperations{SortColumnID: "priority", SortDirection: "desc"})
	assertRuntime(read(path, member), true, false, descending...)
	h.expectProblem(http.MethodGet, continuation, member, nil, http.StatusConflict, "stale_query_cursor")
	reset := set(path, collaborator, updated, nil)
	if reset.Revision <= updated.Revision || reset.HasOverride || reset.Operations != nil {
		h.t.Fatalf("reset did not clear the saved override and advance its guard: %+v", reset)
	}
	assertRuntime(read(path, member), false, true, defaults...)
	return reset
}

func assertRelatedViewSettingsWritesHTTP(h configurationHTTP, admin, editor, projectPath, projectID string, anchor workitembiz.WorkItemSnapshot) {
	h.t.Helper()
	const viewID, sourceID, relationID = "guarded-deliveries", "followups", "delivery-followups"
	const counterpartType = "delivery-attachment"
	const mismatch = "related_view_saved_filter_mismatch"
	const deniedTitle = "blocked guarded create"
	anchorPath := projectPath + "/records/" + anchor.ID
	viewPath := anchorPath + "/related-views/" + viewID
	sourcePath := viewPath + "/sources/" + sourceID
	inputFor := func(title, phase, lane string) workitemmodel.CreateWorkItemInput {
		return workitemmodel.CreateWorkItemInput{TypeID: counterpartType, Title: title, Values: map[string]json.RawMessage{
			"phase": json.RawMessage(`"` + phase + `"`), "lane": json.RawMessage(`"` + lane + `"`),
		}}
	}
	create := func(title, phase, lane string) workitembiz.WorkItemSnapshot {
		h.t.Helper()
		input := inputFor(title, phase, lane)
		input.Values["private-review"] = json.RawMessage(`"guarded-hidden-review-marker"`)
		return configurationHTTPDecode[workitembiz.WorkItemSnapshot](h, http.MethodPost, projectPath+"/records", admin, input, http.StatusCreated)
	}
	seed := create("已关联就绪", "ready", "a")
	good := create("可关联就绪", "ready", "a")
	bad := create("未就绪候选", "waiting", "a")
	outside := create("可调整候选（就绪）", "ready", "b")
	create("可调整候选（未就绪）", "waiting", "b")
	previewTarget := create("用于确认预览的就绪候选", "ready", "a")
	h.request(http.MethodPost, projectPath+"/links", admin, workitemmodel.CreateLinkInput{RelationID: relationID, SourceID: anchor.ID, TargetID: seed.ID}, http.StatusCreated)
	readView := func() workitembiz.RecordRelatedViewPage {
		h.t.Helper()
		return configurationHTTPDecode[workitembiz.RecordRelatedViewPage](h, http.MethodGet, viewPath, editor, nil, http.StatusOK)
	}
	assertItems := func(page workitembiz.RecordRelatedViewPage, want ...string) {
		h.t.Helper()
		ids := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			ids = append(ids, item.RecordID)
		}
		slices.Sort(ids)
		if !slices.Equal(ids, slices.Sorted(slices.Values(want))) {
			h.t.Fatalf("unexpected guarded view results: ids=%v, want %v", ids, want)
		}
	}
	assertLinks := func(want ...string) {
		h.t.Helper()
		page := configurationHTTPDecode[recordLinkHTTPPage](h, http.MethodGet,
			anchorPath+"/links?relationId="+relationID+"&direction=outbound", editor, nil, http.StatusOK)
		ids := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			ids = append(ids, item.Record.ID)
		}
		slices.Sort(ids)
		if !slices.Equal(ids, slices.Sorted(slices.Values(want))) {
			h.t.Fatalf("unexpected persisted links after guarded command: ids=%v, want %v", ids, want)
		}
	}
	operations := func(value string) *viewsmodel.RecordRelatedViewOperations {
		return &viewsmodel.RecordRelatedViewOperations{Filter: &viewsmodel.RecordQueryFilter{
			FieldID: "state", Operator: "eq", Value: json.RawMessage(`"` + value + `"`),
		}}
	}
	set := func(auth string, settings viewsmodel.RecordRelatedViewSettings, operations *viewsmodel.RecordRelatedViewOperations) viewsmodel.RecordRelatedViewSettings {
		h.t.Helper()
		return configurationHTTPDecode[viewsmodel.RecordRelatedViewSettings](h, http.MethodPut, viewPath+"/settings", auth, viewsmodel.RecordRelatedViewSettingsInput{
			ExpectedConfigRevision: settings.ConfigRevision, ExpectedFormID: settings.FormID, ExpectedRevision: settings.Revision,
			Operations: operations, ResetToDefaults: operations == nil,
		}, http.StatusOK)
	}
	baseline := readView()
	assertItems(baseline, seed.ID)
	initial := configurationHTTPDecode[viewsmodel.RecordRelatedViewSettings](h, http.MethodGet, viewPath+"/settings", editor, nil, http.StatusOK)
	readyInLane := &viewsmodel.RecordRelatedViewOperations{Filter: &viewsmodel.RecordQueryFilter{All: []viewsmodel.RecordQueryFilter{
		*operations("就绪").Filter, {FieldID: "queue", Operator: "eq", Value: json.RawMessage(`"A"`)},
	}}}
	current := set(editor, initial, readyInLane)
	if !current.HasOverride || !readView().SettingsApplied {
		h.t.Fatal("the guarded relationship view did not apply its saved setting")
	}
	payload := func(ids ...string) map[string]any {
		targets := make([]crossspacemodel.RelatedViewAttachTarget, 0, len(ids))
		for _, id := range ids {
			targets = append(targets, crossspacemodel.RelatedViewAttachTarget{ProjectID: projectID, RecordID: id})
		}
		return map[string]any{"items": targets, "localGuard": map[string]any{
			"expectedConfigRevision": baseline.ConfigRevision, "expectedFormId": baseline.FormID, "expectedAnchorRevision": baseline.AnchorRevision,
		}}
	}
	candidatePath := func(search string, adjustable bool, limit int, cursor string) string {
		params := url.Values{"viewId": {viewID}, "sourceId": {sourceID}}
		if search != "" {
			params.Set("search", search)
		}
		if adjustable {
			params.Set("adjustable", "true")
		}
		if limit > 0 {
			params.Set("limit", strconv.Itoa(limit))
		}
		if cursor != "" {
			params.Set("cursor", cursor)
		}
		return anchorPath + "/link-candidates?" + params.Encode()
	}
	readCandidates := func(auth, search string, adjustable bool, limit int, cursor string) workitembiz.RecordLinkCandidatePage {
		h.t.Helper()
		return configurationHTTPDecode[workitembiz.RecordLinkCandidatePage](h, http.MethodGet, candidatePath(search, adjustable, limit, cursor), auth, nil, http.StatusOK)
	}
	assertCandidates := func(page workitembiz.RecordLinkCandidatePage, want ...string) {
		h.t.Helper()
		ids := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			ids = append(ids, item.ID)
		}
		if !slices.Equal(slices.Sorted(slices.Values(ids)), slices.Sorted(slices.Values(want))) {
			h.t.Fatalf("unexpected candidate results: got %+v, want %v", page, want)
		}
	}
	assertCandidates(readCandidates(editor, "", false, 0, ""), good.ID, previewTarget.ID)
	first := readCandidates(editor, "", false, 1, "")
	assertCandidates(first, previewTarget.ID)
	if first.NextCursor == "" {
		h.t.Fatal("candidate pagination returned no cursor for a second eligible work item")
	}
	assertCandidates(readCandidates(editor, "", false, 1, first.NextCursor), good.ID)
	adjustable := readCandidates(editor, "可调整候选", true, 0, "")
	assertCandidates(adjustable, outside.ID)
	if !adjustable.AdjustmentSearchAvailable || !adjustable.Items[0].RequiresAdjustment {
		h.t.Fatalf("authorized source adjustment did not project into the saved mapped lane: %+v", adjustable)
	}
	adjustedPreview := configurationHTTPDecode[crossspacemodel.RelatedViewAttachPreview](h, http.MethodPost, sourcePath+":preview-attach", editor, payload(outside.ID), http.StatusOK)
	if len(adjustedPreview.Items) != 1 || len(adjustedPreview.Items[0].Changes) != 1 || adjustedPreview.Items[0].Changes[0].FieldID != "lane" {
		h.t.Fatalf("eligible adjustable candidate did not produce the same attach preview: %+v", adjustedPreview)
	}
	h.expectProblem(http.MethodPost, sourcePath+":attach", editor, payload(outside.ID), http.StatusConflict, "record_link_view_filter_mismatch")
	h.expectProblem(http.MethodPost, sourcePath+":attach", editor, payload(good.ID, bad.ID), http.StatusConflict, mismatch)
	assertLinks(seed.ID)
	for _, query := range []workitemmodel.RecordRelatedViewQuery{{SkipViewDefaults: true}, {Filter: operations("待处理").Filter}} {
		configurationHTTPDecode[workitembiz.RecordRelatedViewPage](h, http.MethodPost, viewPath+":query", editor, query, http.StatusOK)
		assertCandidates(readCandidates(editor, "", false, 0, ""), good.ID, previewTarget.ID)
		h.expectProblem(http.MethodPost, sourcePath+":attach", editor, payload(bad.ID), http.StatusConflict, mismatch)
	}
	assertLinks(seed.ID)
	h.request(http.MethodPost, sourcePath+":attach", editor, payload(good.ID), http.StatusOK)
	assertItems(readView(), seed.ID, good.ID)

	options := configurationHTTPDecode[workitembiz.RecordLinkViewCreateOptions](h, http.MethodGet, sourcePath+"/create-options", editor, nil, http.StatusOK)
	if options.TypeID != counterpartType {
		h.t.Fatalf("guarded source returned an unexpected create type: %+v", options)
	}
	createInView := func(title, phase string) workitemmodel.CreateWorkItemInput {
		input := inputFor(title, phase, "a")
		input.ExpectedConfigRevision = &options.ExpectedConfigRevision
		input.InitialLinks = []workitemmodel.CreateRecordInitialLink{options.InitialLink}
		return input
	}
	h.expectProblem(http.MethodPost, projectPath+"/records", editor, createInView(deniedTitle, "waiting"), http.StatusConflict, mismatch)
	denied := configurationHTTPDecode[workitemquery.RecordQueryPage](h, http.MethodPost, projectPath+"/records:query", editor,
		workitemquery.RecordQueryInput{TypeIDs: []string{counterpartType}, Search: deniedTitle}, http.StatusOK)
	if len(denied.Items) != 0 {
		h.t.Fatalf("rejected guarded create left a persisted work item: %+v", denied.Items)
	}
	assertLinks(seed.ID, good.ID)
	created := configurationHTTPDecode[workitembiz.WorkItemSnapshot](h, http.MethodPost, projectPath+"/records", editor, createInView("guarded ready creation", "ready"), http.StatusCreated)
	assertItems(readView(), seed.ID, good.ID, created.ID)

	request := payload(previewTarget.ID)
	preview := configurationHTTPDecode[crossspacemodel.RelatedViewAttachPreview](h, http.MethodPost, sourcePath+":preview-attach", editor, request, http.StatusOK)
	if preview.PreviewHash == "" {
		h.t.Fatal("guarded preview returned an empty confirmation hash")
	}
	current = set(editor, current, operations("待处理"))
	assertCandidates(readCandidates(editor, "", false, 0, ""), bad.ID)
	h.expectProblem(http.MethodGet, candidatePath("", false, 1, first.NextCursor), editor, nil, http.StatusBadRequest, "invalid_cursor")
	request["previewHash"] = preview.PreviewHash
	h.expectProblem(http.MethodPost, sourcePath+":attach", editor, request, http.StatusConflict, mismatch)
	h.expectProblem(http.MethodPost, sourcePath+":preview-attach", editor, payload(previewTarget.ID), http.StatusConflict, mismatch)
	assertLinks(seed.ID, good.ID, created.ID)
	assertItems(readView())
	current = set(editor, current, nil)
	adoptedDefault := readView()
	if adoptedDefault.SettingsApplied || !adoptedDefault.DefaultsApplied {
		h.t.Fatalf("reset did not restore the published filter: %+v", adoptedDefault)
	}
	assertItems(adoptedDefault, seed.ID, good.ID, created.ID)
	assertCandidates(readCandidates(editor, "", false, 0, ""), previewTarget.ID)
	h.expectProblem(http.MethodPost, sourcePath+":attach", editor, payload(bad.ID), http.StatusConflict, mismatch)
	h.request(http.MethodPost, sourcePath+":attach", editor, payload(previewTarget.ID), http.StatusOK)
	assertItems(readView(), seed.ID, good.ID, created.ID, previewTarget.ID)

	privateCandidate := create("受字段权限保护的候选", "ready", "a")
	privateSetting := &viewsmodel.RecordRelatedViewOperations{Filter: &viewsmodel.RecordQueryFilter{
		FieldID: "private-decision", Operator: "eq", Value: json.RawMessage(`"guarded-hidden-review-marker"`),
	}}
	current = set(admin, current, privateSetting)
	assertCandidates(readCandidates(admin, privateCandidate.Title, false, 0, ""), privateCandidate.ID)
	privateResponse := h.request(http.MethodGet, candidatePath(privateCandidate.Title, false, 0, ""), editor, nil, http.StatusOK)
	var privatePage workitembiz.RecordLinkCandidatePage
	if err := json.Unmarshal(privateResponse, &privatePage); err != nil {
		h.t.Fatal(err)
	}
	assertCandidates(privatePage)
	if bytes.Contains(privateResponse, []byte("guarded-hidden-review-marker")) || bytes.Contains(privateResponse, []byte("private-decision")) {
		h.t.Fatalf("candidate response exposed the unreadable field or its operand: %s", privateResponse)
	}
	h.expectProblem(http.MethodPost, sourcePath+":attach", editor, payload(privateCandidate.ID), http.StatusConflict, mismatch)
	set(admin, current, nil)

	const pageSearch = "分页扫描候选"
	afterEmpty := create(pageSearch+" 可见", "ready", "a")
	// More ineligible records than the server's raw scan window keep the eligible
	// item beyond page one while leaving a continuation for the caller.
	for i := range 52 {
		create(pageSearch+" 不符合 "+strconv.Itoa(i), "waiting", "a")
	}
	empty := readCandidates(editor, pageSearch, false, 1, "")
	assertCandidates(empty)
	if empty.NextCursor == "" {
		h.t.Fatal("a fully filtered raw page dropped the remaining candidate")
	}
	continued := readCandidates(editor, pageSearch, false, 1, empty.NextCursor)
	assertCandidates(continued, afterEmpty.ID)
	if continued.NextCursor != "" {
		h.t.Fatalf("last candidate page unexpectedly has a continuation: %+v", continued)
	}
}

func relatedViewDefaultsHTTPConfiguration(revision int64) configmodel.ProjectDefinition {
	const sourceID = "delivery-records"
	column := func(id, name, kind, fieldID string) configmodel.ProjectRelatedViewColumn {
		return configmodel.ProjectRelatedViewColumn{Kind: "field", ID: id, Name: name, FieldKind: kind,
			Mappings: []configmodel.ProjectRelatedViewColumnMapping{{SourceID: sourceID, FieldID: fieldID}}}
	}
	source := configmodel.ProjectDetailRelatedViewSource{ID: sourceID, Name: "交付工作项", TypeID: "delivery"}
	public := configmodel.ProjectDetailRelatedView{ID: "default-deliveries", Name: "就绪交付", Sources: []configmodel.ProjectDetailRelatedViewSource{source},
		Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}, column("state", "阶段", "select", "phase"),
			column("queue", "分组", "select", "lane"), column("priority", "优先级", "number", "rank"),
			column("review", "内部评审映射", "text", "private-review")},
		Collaborators: &configmodel.ProjectRelatedViewCollaborators{RoleIDs: []string{"reviewer"}},
		DefaultOperations: &viewsmodel.RecordRelatedViewOperations{SortColumnID: "priority", SortDirection: "desc", GroupColumnID: "queue",
			Filter: &viewsmodel.RecordQueryFilter{FieldID: "state", Operator: "eq", Value: json.RawMessage(`"就绪"`)}},
	}
	private := configmodel.ProjectDetailRelatedView{ID: "restricted-review", Name: "内部审核视图", Sources: []configmodel.ProjectDetailRelatedViewSource{source},
		Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}, column("review", "内部评审映射", "text", "private-review")},
		DefaultOperations: &viewsmodel.RecordRelatedViewOperations{
			Filter: &viewsmodel.RecordQueryFilter{FieldID: "review", Operator: "eq", Value: json.RawMessage(`"private-ready-marker"`)}},
	}
	guarded := configmodel.ProjectDetailRelatedView{ID: "guarded-deliveries", Name: "关联交付", Collaborators: &configmodel.ProjectRelatedViewCollaborators{RoleIDs: []string{"reviewer"}},
		Sources: []configmodel.ProjectDetailRelatedViewSource{{ID: "followups", Name: "关联交付附件", RelationID: "delivery-followups", Direction: "outbound",
			Filter: &viewsmodel.RecordQueryFilter{FieldID: "lane", Operator: "eq", Value: json.RawMessage(`"a"`)},
		}},
		Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"},
			{Kind: "field", ID: "state", Name: "阶段", FieldKind: "select", Mappings: []configmodel.ProjectRelatedViewColumnMapping{{SourceID: "followups", FieldID: "phase"}}},
			{Kind: "field", ID: "queue", Name: "分组", FieldKind: "select", Mappings: []configmodel.ProjectRelatedViewColumnMapping{{SourceID: "followups", FieldID: "lane"}}},
			{Kind: "field", ID: "private-decision", Name: "内部关联判定", FieldKind: "text", Mappings: []configmodel.ProjectRelatedViewColumnMapping{{SourceID: "followups", FieldID: "private-review"}}},
		},
		DefaultOperations: &viewsmodel.RecordRelatedViewOperations{Filter: &viewsmodel.RecordQueryFilter{FieldID: "state", Operator: "eq", Value: json.RawMessage(`"就绪"`)}},
	}
	return configmodel.ProjectDefinition{Revision: revision,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "delivery", Key: "delivery", Name: "交付", DetailFormID: "delivery-detail", RoleIDs: []string{"reviewer", "review-reader"},
				WorkflowIDs: []string{},
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "phase"}, {FieldID: "lane"}, {FieldID: "rank"},
					{FieldID: "private-review", ReadRoleIDs: []string{"review-reader"}}},
			},
			{ID: "delivery-attachment", Key: "delivery-attachment", Name: "交付附件", RoleIDs: []string{"review-reader"}, WorkflowIDs: []string{},
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "phase"}, {FieldID: "lane"}, {FieldID: "private-review", ReadRoleIDs: []string{"review-reader"}}},
			},
		},
		Roles: []configmodel.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "视图评审人"}, {ID: "review-reader", Key: "review-reader", Name: "内部评审读取人"}},
		Fields: []configmodel.ProjectField{
			{ID: "phase", Key: "phase", Name: "阶段", Kind: "select", Options: []crossspacemodel.CandidateFieldOption{{ID: "ready", Label: "就绪"}, {ID: "waiting", Label: "待处理"}}},
			{ID: "lane", Key: "lane", Name: "分组", Kind: "select", Options: []crossspacemodel.CandidateFieldOption{{ID: "a", Label: "A"}, {ID: "b", Label: "B"}}},
			{ID: "rank", Key: "rank", Name: "优先级", Kind: "number"},
			{ID: "private-review", Key: "private-review", Name: "内部评审", Kind: "text"},
		},
		Relations: []configmodel.Relation{{ID: "delivery-followups", Name: "后续交付", ReverseName: "来源交付", SourceTypeID: "delivery", TargetTypeID: "delivery-attachment"}},
		Workflows: []configmodel.ProjectWorkflow{},
		Forms: []configmodel.ProjectForm{{ID: "delivery-detail", Key: "delivery-detail", Name: "详情", Context: "detail", TypeID: "delivery",
			Fields: []configmodel.ProjectFormField{{FieldID: "phase"}, {FieldID: "lane"}, {FieldID: "rank"}, {FieldID: "private-review"}},
			DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "delivery", Name: "交付",
				Groups:       []configmodel.ProjectDetailLayoutGroup{{ID: "details", Name: "详情", FieldIDs: []string{"phase", "lane", "rank", "private-review"}}},
				RelatedViews: []configmodel.ProjectDetailRelatedView{public, private, guarded},
			}}},
		}},
	}
}

func assertRelatedViewDefaultsHTTPAuthoring(t *testing.T, config configmodel.ProjectDefinition) {
	t.Helper()
	if len(config.Forms) != 1 || config.Forms[0].DetailLayout == nil || len(config.Forms[0].DetailLayout.Tabs) != 1 ||
		len(config.Forms[0].DetailLayout.Tabs[0].RelatedViews) != 3 {
		t.Fatalf("related views missing from authoring definition: %+v", config.Forms)
	}
	views := config.Forms[0].DetailLayout.Tabs[0].RelatedViews
	if views[0].Collaborators == nil || views[0].Collaborators.Creator || views[0].Collaborators.AnyMember ||
		!slices.Equal(views[0].Collaborators.RoleIDs, []string{"reviewer"}) || views[1].Collaborators != nil {
		t.Fatalf("configured collaborator selection did not survive publication or capture: %+v", views[0].Collaborators)
	}
	public, private := views[0].DefaultOperations, views[1].DefaultOperations
	if public == nil || public.Filter == nil || public.Filter.FieldID != "state" || string(public.Filter.Value) != `"就绪"` ||
		public.SortColumnID != "priority" || public.SortDirection != "desc" || public.GroupColumnID != "queue" ||
		private == nil || private.Filter == nil || private.Filter.FieldID != "review" || string(private.Filter.Value) != `"private-ready-marker"` {
		t.Fatalf("authored defaults did not survive publication or capture: public=%+v private=%+v", public, private)
	}
}

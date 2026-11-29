package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/api"
	"ones.local/backend/internal/store"
)

func TestFieldHelpLinksHTTPOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	repo := store.New(workItemConfigurationHTTPDB(t, ctx))
	tenant, err := repo.CreateTenant(ctx, store.CreateTenantInput{
		Slug: "field-help-links", Name: "字段说明链接验收", AdminLogin: "field-help-admin", AdminName: "空间管理员",
	})
	if err != nil {
		t.Fatal(err)
	}
	memberAuth := func(memberID string) string {
		t.Helper()
		actor := store.Principal{TenantID: tenant.TenantID, MemberID: memberID}
		credential, err := repo.IssueMemberAccessToken(ctx, actor, memberID, store.IssueMemberAccessTokenInput{Name: "字段说明链接验收"})
		if err != nil {
			t.Fatal(err)
		}
		return "Bearer " + credential.Token
	}
	admin := memberAuth(tenant.Setup.MemberID)
	handler := kratoshttp.NewServer(kratoshttp.Timeout(10 * time.Second))
	if err := api.Register(handler, repo, api.Config{}); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	h := configurationHTTP{t, ctx, server}
	const spaces, projects, templates = "/open/v1/spaces", "/open/v1/projects", "/open/v1/templates"
	const typeID, ordinaryID, compoundID = "delivery", "summary", "review-details"
	addMember := func(login, name string) store.TenantMember {
		return configurationHTTPDecode[store.TenantMember](h, http.MethodPost, "/open/v1/tenant/members", admin,
			store.CreateTenantMemberInput{Kind: "human", Name: name, Login: login}, http.StatusCreated)
	}
	reviewer := addMember("field-help-reviewer", "评审人")
	editor := addMember("field-help-editor", "项目编辑")
	reviewerAuth, editorAuth := memberAuth(reviewer.ID), memberAuth(editor.ID)
	space := configurationHTTPDecode[store.Space](h, http.MethodPost, spaces, admin, map[string]string{"name": "交付空间"}, http.StatusCreated)
	draftPath := spaces + "/" + space.ID + "/configuration/draft"
	oldLinks := []store.FieldHelpLink{
		{Label: "交付填写指南", URL: "https://docs.example.test/guide?role=member#delivery"},
		{Label: "检查清单", URL: "http://docs.example.test/checklist"},
	}
	newLinks := []store.FieldHelpLink{{Label: "新版空间手册", URL: "https://docs.example.test/space/v2"}}
	templateLinks := []store.FieldHelpLink{{Label: "新版模板手册", URL: "https://docs.example.test/template/v2"}}
	privateLinks := []store.FieldHelpLink{{Label: "hidden-review-guide", URL: "https://private.example.test/review"}}
	childLinks := []store.FieldHelpLink{{Label: "hidden-proof-guide", URL: "https://private.example.test/proof"}}
	checkLinks := func(actual, expected []store.FieldHelpLink) {
		t.Helper()
		if !slices.Equal(actual, expected) {
			t.Fatalf("unexpected ordered field help links: got %+v, want %+v", actual, expected)
		}
	}
	checkDefinition := func(config store.SpaceConfiguration, expected []store.FieldHelpLink) {
		t.Helper()
		for _, field := range config.Fields {
			switch field.ID {
			case ordinaryID:
				checkLinks(field.HelpLinks, expected)
			case compoundID:
				checkLinks(field.HelpLinks, privateLinks)
				if len(field.Children) != 1 {
					t.Fatalf("compound field lost its child: %+v", field)
				}
				checkLinks(field.Children[0].HelpLinks, childLinks)
			}
		}
		if len(config.Fields) != 2 {
			t.Fatalf("definition lost its fields: %+v", config.Fields)
		}
	}
	definition := func(revision int64, links []store.FieldHelpLink) store.SpaceConfiguration {
		return store.SpaceConfiguration{Revision: revision,
			Types: []store.SpaceType{{ID: typeID, Key: typeID, Name: "交付", RoleIDs: []string{"reviewer"}, WorkflowIDs: []string{}, CreateFormID: "create", DetailFormID: "detail",
				FieldBindings: []store.SpaceFieldBinding{{FieldID: ordinaryID}, {FieldID: compoundID, ReadRoleIDs: []string{"reviewer"}}}}},
			Roles: []store.SpaceRole{{ID: "reviewer", Key: "reviewer", Name: "评审人"}}, Relations: []store.Relation{}, Workflows: []store.SpaceWorkflow{},
			Forms: []store.SpaceForm{
				{ID: "create", Key: "create", Name: "创建", Context: "create", TypeID: typeID, Fields: []store.SpaceFormField{{FieldID: ordinaryID}, {FieldID: compoundID}}},
				{ID: "detail", Key: "detail", Name: "详情", Context: "detail", TypeID: typeID, Fields: []store.SpaceFormField{{FieldID: ordinaryID}, {FieldID: compoundID}}},
			},
			Fields: []store.SpaceField{
				{ID: ordinaryID, Key: ordinaryID, Name: "摘要", Kind: "text", HelpText: "填写交付摘要。", HelpLinks: slices.Clone(links)},
				{ID: compoundID, Key: compoundID, Name: "评审详情", Kind: "compound", HelpText: "hidden-review-text", HelpLinks: slices.Clone(privateLinks),
					Children: []store.CompoundFieldChild{{ID: "proof", Name: "证据", Kind: "url", HelpText: "hidden-proof-text", HelpLinks: slices.Clone(childLinks)}}},
			},
		}
	}
	readDraft := func(path string) store.SpaceConfiguration {
		return configurationHTTPDecode[store.SpaceConfiguration](h, http.MethodGet, path, admin, nil, http.StatusOK)
	}
	publishSpace := func(config store.SpaceConfiguration) store.SpaceRelease {
		t.Helper()
		config = configurationHTTPDecode[store.SpaceConfiguration](h, http.MethodPut, draftPath, admin, config, http.StatusOK)
		return configurationHTTPDecode[store.SpaceRelease](h, http.MethodPost, spaces+"/"+space.ID+"/configuration:publish", admin,
			map[string]int64{"draftRevision": config.Revision}, http.StatusOK)
	}
	first := publishSpace(definition(readDraft(draftPath).Revision, oldLinks))
	checkDefinition(first.Configuration, oldLinks)
	beforeInvalid := readDraft(draftPath)
	for i, badURL := range []string{"docs.example.test/no-scheme", "https://user:credential@example.test/review", "javascript:alert(1)"} {
		invalid := definition(beforeInvalid.Revision, oldLinks)
		links := [][]store.FieldHelpLink{invalid.Fields[0].HelpLinks, invalid.Fields[1].HelpLinks, invalid.Fields[1].Children[0].HelpLinks}
		links[i][0].URL = badURL
		h.expectProblem(http.MethodPut, draftPath, admin, invalid, http.StatusBadRequest, "invalid_field_help_links")
	}
	if after := readDraft(draftPath); !reflect.DeepEqual(after, beforeInvalid) {
		t.Fatal("an invalid help link mutated the saved space draft")
	}

	createProject := func(name string, spaceRevision, templateRevision int64, templateID string) store.Project {
		t.Helper()
		project := configurationHTTPDecode[store.Project](h, http.MethodPost, projects, admin,
			store.CreateProjectInput{Name: name, SpaceID: space.ID, SpaceReleaseRevision: spaceRevision,
				TemplateID: templateID, TemplateRevision: templateRevision}, http.StatusCreated)
		for _, member := range []store.TenantMember{editor, reviewer} {
			h.request(http.MethodPut, projects+"/"+project.ID+"/members/"+member.ID, admin, map[string]string{"role": "editor"}, http.StatusOK)
		}
		return project
	}
	assertForm := func(path, auth string, links []store.FieldHelpLink, restricted bool) store.RecordForm {
		t.Helper()
		raw := h.request(http.MethodGet, path, auth, nil, http.StatusOK)
		var form store.RecordForm
		if err := json.Unmarshal(raw, &form); err != nil {
			t.Fatal(err)
		}
		ordinary := slices.IndexFunc(form.Fields, func(field store.RecordFormField) bool { return field.ID == ordinaryID })
		compound := slices.IndexFunc(form.Fields, func(field store.RecordFormField) bool { return field.ID == compoundID })
		if ordinary == -1 || form.Fields[ordinary].HelpText != "填写交付摘要。" || (compound >= 0) != restricted {
			t.Fatalf("unexpected form help projection for %s: %+v", path, form.Fields)
		}
		checkLinks(form.Fields[ordinary].HelpLinks, links)
		if restricted {
			field := form.Fields[compound]
			checkLinks(field.HelpLinks, privateLinks)
			if len(field.Children) != 1 || field.Children[0].HelpText != "hidden-proof-text" {
				t.Fatalf("compound child help missing: %+v", field)
			}
			checkLinks(field.Children[0].HelpLinks, childLinks)
		} else {
			for _, token := range []string{privateLinks[0].Label, privateLinks[0].URL, childLinks[0].Label, childLinks[0].URL, "hidden-review-text", "hidden-proof-text"} {
				if bytes.Contains(raw, []byte(token)) {
					t.Fatalf("runtime response exposed masked field guidance for %s", path)
				}
			}
		}
		return form
	}
	createRecord := func(path string) store.Record {
		t.Helper()
		return configurationHTTPDecode[store.Record](h, http.MethodPost, path+"/records", admin,
			store.CreateRecordInput{TypeID: typeID, Title: "带说明的交付", RoleAssignments: map[string][]string{"reviewer": {reviewer.ID}}}, http.StatusCreated)
	}
	createFormSuffix := "/record-types/" + typeID + "/create-form"
	project := createProject("空间发布项目", first.Revision, 0, "")
	projectPath := projects + "/" + project.ID
	record := createRecord(projectPath)
	detailPath := projectPath + "/records/" + record.ID + "/detail-form"
	pinned := assertForm(projectPath+createFormSuffix, editorAuth, oldLinks, false)
	assertForm(projectPath+createFormSuffix, admin, oldLinks, true)
	assertForm(detailPath, reviewerAuth, oldLinks, true)
	assertForm(detailPath, editorAuth, oldLinks, false)
	assertWorkspace := func(path string) {
		t.Helper()
		raw := h.request(http.MethodGet, path+"/workspace", editorAuth, nil, http.StatusOK)
		if bytes.Contains(raw, []byte(`"helpLinks"`)) || bytes.Contains(raw, []byte(`"helpText"`)) {
			t.Fatal("unscoped workspace configuration exposed field guidance")
		}
	}
	assertWorkspace(projectPath)

	scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	app := configurationHTTPDecode[store.Application](h, http.MethodPost, "/open/v1/applications", admin,
		store.CreateApplicationInput{Name: "字段说明读取应用", Visibility: "private", Scopes: scopes}, http.StatusCreated)
	installation := configurationHTTPDecode[store.ApplicationInstallationCredential](h, http.MethodPost, "/open/v1/application-installations", admin,
		store.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes}, http.StatusCreated)
	h.request(http.MethodPut, "/open/v1/application-installations/"+installation.Installation.ID+"/projects/"+project.ID, admin,
		map[string]string{"role": "editor"}, http.StatusOK)
	basic := &http.Request{Header: make(http.Header)}
	basic.SetBasicAuth(installation.ClientID, installation.ClientSecret)
	token := configurationHTTPDecode[store.ApplicationAccessToken](h, http.MethodPost, "/oauth/token", basic.Header.Get("Authorization"),
		url.Values{"grant_type": {"client_credentials"}, "scope": {scopes[0] + " " + scopes[1]}}, http.StatusOK)
	application := "Bearer " + token.AccessToken
	assertForm(projectPath+createFormSuffix, application, oldLinks, false)
	assertForm(detailPath, application, oldLinks, false)
	for _, auth := range []string{editorAuth, application} {
		schema := configurationHTTPDecode[store.ProjectRecordSchema](h, http.MethodGet, projectPath+"/record-schema", auth, nil, http.StatusOK)
		if len(schema.Types) != 1 || len(schema.Types[0].Fields) != 1 || schema.Types[0].Fields[0].ID != ordinaryID {
			t.Fatalf("project schema did not mask the restricted field: %+v", schema)
		}
		checkLinks(schema.Types[0].Fields[0].HelpLinks, oldLinks)
	}

	second := publishSpace(definition(beforeInvalid.Revision, newLinks))
	checkDefinition(second.Configuration, newLinks)
	assertForm(projectPath+createFormSuffix, admin, oldLinks, true)
	assertForm(detailPath, reviewerAuth, oldLinks, true)
	copy := configurationHTTPDecode[store.Space](h, http.MethodPost, spaces, admin,
		store.CopySpaceFromReleaseInput{Name: "复制历史版本", SourceSpaceID: space.ID, SourceReleaseRevision: first.Revision}, http.StatusCreated)
	checkDefinition(readDraft(spaces+"/"+copy.ID+"/configuration/draft"), oldLinks)

	preview := configurationHTTPDecode[store.ProjectTemplateCapturePreview](h, http.MethodGet, projectPath+"/template-capture-preview?independentDefinitions=true", admin, nil, http.StatusOK)
	if preview.SpaceConfiguration == nil {
		t.Fatal("independent template copy omitted the published space configuration")
	}
	checkDefinition(*preview.SpaceConfiguration, oldLinks)
	template := configurationHTTPDecode[store.Template](h, http.MethodPost, templates, admin,
		store.CreateTemplateInput{ProjectID: project.ID, Name: "独立字段说明模板", DraftOnly: true, IndependentDefinitions: true,
			CapturePreviewHash: preview.PreviewHash}, http.StatusCreated)
	templateDraftPath := templates + "/" + template.ID + "/draft"
	readTemplate := func() store.ProjectTemplateDraft {
		t.Helper()
		draft := configurationHTTPDecode[store.ProjectTemplateDraft](h, http.MethodGet, templateDraftPath, admin, nil, http.StatusOK)
		if draft.SpaceConfiguration == nil {
			t.Fatal("independent template omitted its field definitions")
		}
		return draft
	}
	publishTemplate := func(revision int64) store.ProjectTemplateRelease {
		t.Helper()
		return configurationHTTPDecode[store.ProjectTemplateRelease](h, http.MethodPost, templateDraftPath+":publish", admin,
			map[string]int64{"draftRevision": revision}, http.StatusOK)
	}
	captured := readTemplate()
	checkDefinition(*captured.SpaceConfiguration, oldLinks)
	templateV1 := publishTemplate(captured.DraftRevision)
	templateProject := createProject("已有模板项目", 0, templateV1.Revision, template.ID)
	templateProjectPath := projects + "/" + templateProject.ID
	templateRecord := createRecord(templateProjectPath)
	assertWorkspace(templateProjectPath)
	templateCurrent := readTemplate()
	badDefinition := definition(templateCurrent.SpaceConfiguration.Revision, templateLinks)
	badDefinition.Fields[1].Children[0].HelpLinks[0].URL = "ftp://docs.example.test/legacy"
	saveTemplate := store.SaveProjectTemplateDraftInput{DraftRevision: templateCurrent.DraftRevision, Name: template.Name, SpaceConfiguration: &badDefinition}
	h.expectProblem(http.MethodPut, templateDraftPath, admin, saveTemplate, http.StatusBadRequest, "invalid_field_help_links")
	if after := readTemplate(); !reflect.DeepEqual(after, templateCurrent) {
		t.Fatal("an invalid compound child link mutated the saved template draft")
	}
	newDefinition := definition(templateCurrent.SpaceConfiguration.Revision, templateLinks)
	saveTemplate.SpaceConfiguration = &newDefinition
	updated := configurationHTTPDecode[store.ProjectTemplateDraft](h, http.MethodPut, templateDraftPath, admin, saveTemplate, http.StatusOK)
	checkDefinition(*updated.SpaceConfiguration, templateLinks)
	templateV2 := publishTemplate(updated.DraftRevision)
	assertForm(templateProjectPath+createFormSuffix, admin, oldLinks, true)
	assertForm(templateProjectPath+"/records/"+templateRecord.ID+"/detail-form", reviewerAuth, oldLinks, true)
	historical := createProject("按历史模板新建项目", 0, templateV1.Revision, template.ID)
	assertForm(projects+"/"+historical.ID+createFormSuffix, admin, oldLinks, true)
	latest := createProject("按新版模板新建项目", 0, templateV2.Revision, template.ID)
	latestPath := projects + "/" + latest.ID
	latestRecord := createRecord(latestPath)
	assertForm(latestPath+createFormSuffix, editorAuth, templateLinks, false)
	assertForm(latestPath+"/records/"+latestRecord.ID+"/detail-form", reviewerAuth, templateLinks, true)

	h.request(http.MethodPost, projectPath+"/configuration:adopt-space-release", admin,
		map[string]int64{"expectedRevision": pinned.ConfigRevision, "releaseRevision": second.Revision}, http.StatusOK)
	assertForm(projectPath+createFormSuffix, admin, newLinks, true)
	assertForm(detailPath, reviewerAuth, newLinks, true)
	assertForm(detailPath, application, newLinks, false)
}

package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	identitydata "github.com/AsterLabsHQ/aster-server/internal/data/identity"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestFieldHelpLinksHTTPOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := workItemConfigurationHTTPDB(t, ctx)
	identity := newIdentityTestService(db)
	tenant, err := identity.CreateTenant(ctx, identitydata.CreateTenantInput{
		Slug: "field-help-links", Name: "字段说明链接验收", OwnerLogin: "field-help-admin", OwnerName: "空间管理员",
	})
	if err != nil {
		t.Fatal(err)
	}
	memberAuth := func(memberID string) string {
		t.Helper()
		actor := testworld.Actor{TenantID: tenant.TenantID, MemberID: memberID}
		credential, err := identity.IssueMemberAccessToken(ctx, identityTestSubject(t, actor), memberID, identitybiz.IssueMemberAccessTokenInput{Name: "字段说明链接验收"})
		if err != nil {
			t.Fatal(err)
		}
		return "Bearer " + credential.Token
	}
	admin := memberAuth(tenant.MemberID)
	handler := kratoshttp.NewServer(kratoshttp.Timeout(10 * time.Second))
	if err := api.Register(handler, tenantHTTPConfig(db, api.Config{Identity: identity, Definition: newDefinitionTestService(db, identity), OpenPlatform: newOpenPlatformTestService(db), WorkItem: newWorkItemTestService(db)}, identity)); err != nil {
		t.Fatal(err)
	}
	server := orgHTTPTestServer(t, handler, identity, tenant.TenantID)
	defer server.Close()
	h := configurationHTTP{t, ctx, server}
	const spaces, projects, templates = "/open/v1/spaces", "/open/v1/projects", "/open/v1/templates"
	const typeID, ordinaryID, compoundID = "delivery", "summary", "review-details"
	addMember := func(login, name string) identitybiz.TenantMember {
		return configurationHTTPDecode[identitybiz.TenantMember](h, http.MethodPost, "/open/v1/tenant/members", admin,
			identitybiz.CreateTenantMemberInput{Kind: "human", Name: name, Login: login}, http.StatusCreated)
	}
	reviewer := addMember("field-help-reviewer", "评审人")
	editor := addMember("field-help-editor", "项目编辑")
	reviewerAuth, editorAuth := memberAuth(reviewer.ID), memberAuth(editor.ID)
	space := configurationHTTPDecode[definitionmodel.Space](h, http.MethodPost, spaces, admin, map[string]string{"name": "交付空间"}, http.StatusCreated)
	oldLinks := []configmodel.FieldHelpLink{
		{Label: "交付填写指南", URL: "https://docs.example.test/guide?role=member#delivery"},
		{Label: "检查清单", URL: "http://docs.example.test/checklist"},
	}
	newLinks := []configmodel.FieldHelpLink{{Label: "新版空间手册", URL: "https://docs.example.test/space/v2"}}
	templateLinks := []configmodel.FieldHelpLink{{Label: "新版模板手册", URL: "https://docs.example.test/template/v2"}}
	privateLinks := []configmodel.FieldHelpLink{{Label: "hidden-review-guide", URL: "https://private.example.test/review"}}
	childLinks := []configmodel.FieldHelpLink{{Label: "hidden-proof-guide", URL: "https://private.example.test/proof"}}
	checkLinks := func(actual, expected []configmodel.FieldHelpLink) {
		t.Helper()
		if !slices.Equal(actual, expected) {
			t.Fatalf("unexpected ordered field help links: got %+v, want %+v", actual, expected)
		}
	}
	checkDefinition := func(config configmodel.ProjectDefinition, expected []configmodel.FieldHelpLink) {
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
	definition := func(revision int64, links []configmodel.FieldHelpLink) configmodel.ProjectDefinition {
		return configmodel.ProjectDefinition{Revision: revision,
			Types: []configmodel.ProjectWorkItemType{{ID: typeID, Key: typeID, Name: "交付", RoleIDs: []string{"reviewer"}, WorkflowIDs: []string{}, CreateFormID: "create", DetailFormID: "detail",
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: ordinaryID}, {FieldID: compoundID, ReadRoleIDs: []string{"reviewer"}}}}},
			Roles: []configmodel.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "评审人"}}, Relations: []configmodel.Relation{}, Workflows: []configmodel.ProjectWorkflow{},
			Forms: []configmodel.ProjectForm{
				{ID: "create", Key: "create", Name: "创建", Context: "create", TypeID: typeID, Fields: []configmodel.ProjectFormField{{FieldID: ordinaryID}, {FieldID: compoundID}}},
				{ID: "detail", Key: "detail", Name: "详情", Context: "detail", TypeID: typeID, Fields: []configmodel.ProjectFormField{{FieldID: ordinaryID}, {FieldID: compoundID}}},
			},
			Fields: []configmodel.ProjectField{
				{ID: ordinaryID, Key: ordinaryID, Name: "摘要", Kind: "text", HelpText: "填写交付摘要。", HelpLinks: slices.Clone(links)},
				{ID: compoundID, Key: compoundID, Name: "评审详情", Kind: "compound", HelpText: "hidden-review-text", HelpLinks: slices.Clone(privateLinks),
					Children: []configmodel.CompoundFieldChild{{ID: "proof", Name: "证据", Kind: "url", HelpText: "hidden-proof-text", HelpLinks: slices.Clone(childLinks)}}},
			},
		}
	}
	createProject := func(name string, templateRevision int64, templateID string) definitionmodel.Project {
		t.Helper()
		project := configurationHTTPDecode[definitionmodel.Project](h, http.MethodPost, projects, admin,
			configmodel.CreateProjectInput{Name: name, SpaceID: space.ID, TemplateID: templateID, TemplateRevision: templateRevision}, http.StatusCreated)
		for _, member := range []identitybiz.TenantMember{editor, reviewer} {
			h.request(http.MethodPut, projects+"/"+project.ID+"/members/"+member.ID, admin, map[string]string{"role": "editor"}, http.StatusOK)
		}
		return project
	}
	project := createProject("项目自有定义", 0, "")
	projectPath := projects + "/" + project.ID
	draftPath := projectPath + "/definition-draft"
	readDraft := func() configmodel.ProjectDefinitionDraft {
		t.Helper()
		return configurationHTTPDecode[configmodel.ProjectDefinitionDraft](h, http.MethodGet, draftPath, admin, nil, http.StatusOK)
	}
	draftInput := func(draft configmodel.ProjectDefinitionDraft, config configmodel.ProjectDefinition) configmodel.SaveProjectDefinitionDraftInput {
		return configmodel.SaveProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: config}
	}
	saveDraft := func(config configmodel.ProjectDefinition) configmodel.ProjectDefinitionDraft {
		t.Helper()
		return configurationHTTPDecode[configmodel.ProjectDefinitionDraft](h, http.MethodPut, draftPath, admin, draftInput(readDraft(), config), http.StatusOK)
	}
	publishDraft := func(draft configmodel.ProjectDefinitionDraft) {
		t.Helper()
		h.request(http.MethodPost, draftPath+":publish", admin,
			configmodel.PublishProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision}, http.StatusOK)
	}
	firstDraft := saveDraft(definition(0, oldLinks))
	checkDefinition(firstDraft.Configuration, oldLinks)
	publishDraft(firstDraft)
	beforeInvalid := readDraft()
	for i, badURL := range []string{"docs.example.test/no-scheme", "https://user:credential@example.test/review", "javascript:alert(1)"} {
		invalid := definition(0, oldLinks)
		links := [][]configmodel.FieldHelpLink{invalid.Fields[0].HelpLinks, invalid.Fields[1].HelpLinks, invalid.Fields[1].Children[0].HelpLinks}
		links[i][0].URL = badURL
		h.expectProblem(http.MethodPut, draftPath, admin, draftInput(beforeInvalid, invalid), http.StatusBadRequest, "invalid_field_help_links")
	}
	if after := readDraft(); !reflect.DeepEqual(after, beforeInvalid) {
		t.Fatal("an invalid help link mutated the saved definition draft")
	}

	assertForm := func(path, auth string, links []configmodel.FieldHelpLink, restricted bool) workitemmodel.RecordForm {
		t.Helper()
		raw := h.request(http.MethodGet, path, auth, nil, http.StatusOK)
		var form workitemmodel.RecordForm
		if err := json.Unmarshal(raw, &form); err != nil {
			t.Fatal(err)
		}
		ordinary := slices.IndexFunc(form.Fields, func(field workitemmodel.RecordFormField) bool { return field.ID == ordinaryID })
		compound := slices.IndexFunc(form.Fields, func(field workitemmodel.RecordFormField) bool { return field.ID == compoundID })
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
	createRecord := func(path string) workitembiz.WorkItemSnapshot {
		t.Helper()
		return configurationHTTPDecode[workitembiz.WorkItemSnapshot](h, http.MethodPost, path+"/records", admin,
			workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: "带说明的交付", RoleAssignments: map[string][]string{"reviewer": {reviewer.ID}}}, http.StatusCreated)
	}
	createFormSuffix := "/record-types/" + typeID + "/create-form"
	record := createRecord(projectPath)
	detailPath := projectPath + "/records/" + record.ID + "/detail-form"
	assertForm(projectPath+createFormSuffix, editorAuth, oldLinks, false)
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

	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite}
	app := configurationHTTPDecode[openplatformbiz.Application](h, http.MethodPost, "/open/v1/applications", admin,
		openplatformbiz.CreateApplicationInput{Name: "字段说明读取应用", Visibility: "private", Scopes: scopes}, http.StatusCreated)
	installation := configurationHTTPDecode[openplatformbiz.ApplicationInstallationCredential](h, http.MethodPost, "/open/v1/application-installations", admin,
		openplatformbiz.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes}, http.StatusCreated)
	h.request(http.MethodPut, "/open/v1/application-installations/"+installation.Installation.ID+"/projects/"+project.ID, admin,
		map[string]any{"role": "editor", "automationAssign": false}, http.StatusOK)
	basic := &http.Request{Header: make(http.Header)}
	basic.SetBasicAuth(installation.ClientID, installation.ClientSecret)
	token := configurationHTTPDecode[openplatformbiz.ApplicationAccessToken](h, http.MethodPost, "/oauth/token", basic.Header.Get("Authorization"),
		url.Values{"grant_type": {"client_credentials"}, "scope": {scopes[0] + " " + scopes[1]}}, http.StatusOK)
	application := "Bearer " + token.AccessToken
	assertForm(projectPath+createFormSuffix, application, oldLinks, false)
	assertForm(detailPath, application, oldLinks, false)
	for _, auth := range []string{editorAuth, application} {
		schema := configurationHTTPDecode[workitembiz.ProjectRecordSchema](h, http.MethodGet, projectPath+"/record-schema", auth, nil, http.StatusOK)
		if len(schema.Types) != 1 || len(schema.Types[0].Fields) != 1 || schema.Types[0].Fields[0].ID != ordinaryID {
			t.Fatalf("project schema did not mask the restricted field: %+v", schema)
		}
		checkLinks(schema.Types[0].Fields[0].HelpLinks, oldLinks)
	}

	secondDraft := saveDraft(definition(0, newLinks))
	checkDefinition(secondDraft.Configuration, newLinks)
	assertForm(projectPath+createFormSuffix, admin, oldLinks, true)
	assertForm(detailPath, reviewerAuth, oldLinks, true)

	preview := configurationHTTPDecode[configmodel.ProjectTemplateCapturePreview](h, http.MethodGet, projectPath+"/template-capture-preview", admin, nil, http.StatusOK)
	if preview.Definition == nil {
		t.Fatal("template capture omitted the published project definition")
	}
	checkDefinition(*preview.Definition, oldLinks)
	template := configurationHTTPDecode[configmodel.Template](h, http.MethodPost, templates, admin,
		configmodel.CreateTemplateInput{ProjectID: project.ID, Name: "字段说明模板", DraftOnly: true,
			CapturePreviewHash: preview.PreviewHash}, http.StatusCreated)
	templateDraftPath := templates + "/" + template.ID + "/draft"
	readTemplate := func() configmodel.ProjectTemplateDraft {
		t.Helper()
		draft := configurationHTTPDecode[configmodel.ProjectTemplateDraft](h, http.MethodGet, templateDraftPath, admin, nil, http.StatusOK)
		if draft.Definition == nil {
			t.Fatal("template omitted its field definitions")
		}
		return draft
	}
	publishTemplate := func(revision int64) configmodel.ProjectTemplateRelease {
		t.Helper()
		return configurationHTTPDecode[configmodel.ProjectTemplateRelease](h, http.MethodPost, templateDraftPath+":publish", admin,
			map[string]int64{"draftRevision": revision}, http.StatusOK)
	}
	captured := readTemplate()
	checkDefinition(*captured.Definition, oldLinks)
	templateV1 := publishTemplate(captured.DraftRevision)
	templateProject := createProject("已有模板项目", templateV1.Revision, template.ID)
	templateProjectPath := projects + "/" + templateProject.ID
	templateRecord := createRecord(templateProjectPath)
	assertWorkspace(templateProjectPath)
	templateCurrent := readTemplate()
	badDefinition := definition(templateCurrent.Definition.Revision, templateLinks)
	badDefinition.Fields[1].Children[0].HelpLinks[0].URL = "ftp://docs.example.test/legacy"
	saveTemplate := configmodel.SaveProjectTemplateDraftInput{DraftRevision: templateCurrent.DraftRevision, Name: template.Name, Definition: &badDefinition}
	h.expectProblem(http.MethodPut, templateDraftPath, admin, saveTemplate, http.StatusBadRequest, "invalid_field_help_links")
	if after := readTemplate(); !reflect.DeepEqual(after, templateCurrent) {
		t.Fatal("an invalid compound child link mutated the saved template draft")
	}
	newDefinition := definition(templateCurrent.Definition.Revision, templateLinks)
	saveTemplate.Definition = &newDefinition
	updated := configurationHTTPDecode[configmodel.ProjectTemplateDraft](h, http.MethodPut, templateDraftPath, admin, saveTemplate, http.StatusOK)
	checkDefinition(*updated.Definition, templateLinks)
	templateV2 := publishTemplate(updated.DraftRevision)
	assertForm(templateProjectPath+createFormSuffix, admin, oldLinks, true)
	assertForm(templateProjectPath+"/records/"+templateRecord.ID+"/detail-form", reviewerAuth, oldLinks, true)
	historical := createProject("按历史模板新建项目", templateV1.Revision, template.ID)
	assertForm(projects+"/"+historical.ID+createFormSuffix, admin, oldLinks, true)
	latest := createProject("按新版模板新建项目", templateV2.Revision, template.ID)
	latestPath := projects + "/" + latest.ID
	latestRecord := createRecord(latestPath)
	assertForm(latestPath+createFormSuffix, editorAuth, templateLinks, false)
	assertForm(latestPath+"/records/"+latestRecord.ID+"/detail-form", reviewerAuth, templateLinks, true)

	publishDraft(secondDraft)
	assertForm(projectPath+createFormSuffix, admin, newLinks, true)
	assertForm(detailPath, reviewerAuth, newLinks, true)
	assertForm(detailPath, application, newLinks, false)
}

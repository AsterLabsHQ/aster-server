package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/api"
	"ones.local/backend/internal/store"
)

func TestRecordRelatedViewTitleHTTPOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	repo := store.New(workItemConfigurationHTTPDB(t, ctx))
	tenant, err := repo.CreateTenant(ctx, store.CreateTenantInput{
		Slug: "view-title", Name: "关联视图标题验收", AdminLogin: "view-title-admin", AdminName: "视图管理员",
	})
	if err != nil {
		t.Fatal(err)
	}
	authFor := func(memberID string) string {
		t.Helper()
		actor := store.Principal{TenantID: tenant.TenantID, MemberID: memberID}
		credential, err := repo.IssueMemberAccessToken(ctx, actor, memberID, store.IssueMemberAccessTokenInput{Name: "标题验收凭据"})
		if err != nil {
			t.Fatal(err)
		}
		return "Bearer " + credential.Token
	}
	admin := authFor(tenant.Setup.MemberID)
	handler := kratoshttp.NewServer(kratoshttp.Timeout(10 * time.Second))
	if err := api.Register(handler, repo, api.Config{}); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	h := configurationHTTP{t, ctx, server}
	newReader := func(login, name string) store.TenantMember {
		t.Helper()
		return configurationHTTPDecode[store.TenantMember](h, http.MethodPost, "/open/v1/tenant/members", admin,
			store.CreateTenantMemberInput{Kind: "human", Login: login, Name: name}, http.StatusCreated)
	}
	allowed := newReader("title-reviewer", "评审读者")
	viewer := newReader("title-viewer", "普通读者")
	allowedAuth, viewerAuth := authFor(allowed.ID), authFor(viewer.ID)

	const projects, spaces, templates = "/open/v1/projects", "/open/v1/spaces", "/open/v1/templates"
	const viewID, fallback = "default-deliveries", "固定交付视图"
	const marker, changedMarker = "private-view-title-marker", "changed-view-title-marker"
	nameParts := func(prefix string) []store.SpaceRelatedViewNamePart {
		return []store.SpaceRelatedViewNamePart{{Text: prefix}, {RecordTitle: true}, {Text: " / "}, {FieldID: "phase"},
			{Text: " / "}, {FieldID: "private-review"}}
	}
	setTitle := func(config store.SpaceConfiguration, prefix string) store.SpaceConfiguration {
		view := &config.Forms[0].DetailLayout.Tabs[0].RelatedViews[0]
		view.Name, view.NameTemplate = fallback, nameParts(prefix)
		return config
	}
	assertDefinition := func(config *store.SpaceConfiguration, prefix string) {
		t.Helper()
		if config == nil || len(config.Forms) != 1 || config.Forms[0].DetailLayout == nil ||
			len(config.Forms[0].DetailLayout.Tabs) != 1 || len(config.Forms[0].DetailLayout.Tabs[0].RelatedViews) == 0 {
			t.Fatalf("authoring configuration omitted the related view: %+v", config)
		}
		view := config.Forms[0].DetailLayout.Tabs[0].RelatedViews[0]
		if view.ID != viewID || view.Name != fallback || !slices.Equal(view.NameTemplate, nameParts(prefix)) {
			t.Fatalf("authoring configuration did not retain the template: %+v", view)
		}
	}
	space := configurationHTTPDecode[store.Space](h, http.MethodPost, spaces, admin, map[string]string{"name": "标题配置空间"}, http.StatusCreated)
	spacePath := spaces + "/" + space.ID
	draftPath := spacePath + "/configuration/draft"
	readSpaceDraft := func() store.SpaceConfiguration {
		t.Helper()
		return configurationHTTPDecode[store.SpaceConfiguration](h, http.MethodGet, draftPath, admin, nil, http.StatusOK)
	}
	publishSpace := func(config store.SpaceConfiguration, prefix string) store.SpaceRelease {
		t.Helper()
		draft := configurationHTTPDecode[store.SpaceConfiguration](h, http.MethodPut, draftPath, admin, setTitle(config, prefix), http.StatusOK)
		assertDefinition(&draft, prefix)
		release := configurationHTTPDecode[store.SpaceRelease](h, http.MethodPost, spacePath+"/configuration:publish", admin,
			map[string]int64{"draftRevision": draft.Revision}, http.StatusOK)
		assertDefinition(&release.Configuration, prefix)
		return release
	}
	const spaceV1, spaceV2, templateV2 = "空间一版 ", "空间二版 ", "模板二版 "
	first := publishSpace(relatedViewDefaultsHTTPConfiguration(readSpaceDraft().Revision), spaceV1)
	createProject := func(name, templateID string, spaceRevision, templateRevision int64) store.Project {
		t.Helper()
		project := configurationHTTPDecode[store.Project](h, http.MethodPost, projects, admin,
			store.CreateProjectInput{Name: name, SpaceID: space.ID, SpaceReleaseRevision: spaceRevision,
				TemplateID: templateID, TemplateRevision: templateRevision}, http.StatusCreated)
		h.request(http.MethodPut, projects+"/"+project.ID+"/members/"+allowed.ID, admin, map[string]string{"role": "viewer"}, http.StatusOK)
		return project
	}
	project := createProject("工作项目", "", first.Revision, 0)
	projectPath := projects + "/" + project.ID
	h.request(http.MethodPut, projectPath+"/members/"+viewer.ID, admin, map[string]string{"role": "viewer"}, http.StatusOK)
	createAnchor := func(projectID, title, review string) store.Record {
		t.Helper()
		values := map[string]json.RawMessage{"phase": json.RawMessage(`"ready"`)}
		if review != "" {
			raw, err := json.Marshal(review)
			if err != nil {
				t.Fatal(err)
			}
			values["private-review"] = raw
		}
		return configurationHTTPDecode[store.Record](h, http.MethodPost, projects+"/"+projectID+"/records", admin,
			store.CreateRecordInput{TypeID: "delivery", Title: title, Values: values, RoleAssignments: map[string][]string{"review-reader": {allowed.ID}}},
			http.StatusCreated)
	}
	assertRuntime := func(projectID string, record store.Record, auth, want string, forbidden ...string) store.RecordForm {
		t.Helper()
		path := projects + "/" + projectID + "/records/" + record.ID
		viewPath := path + "/related-views/" + viewID
		detailRaw := h.request(http.MethodGet, path+"/detail-form", auth, nil, http.StatusOK)
		pageRaw := h.request(http.MethodGet, viewPath, auth, nil, http.StatusOK)
		queryRaw := h.request(http.MethodPost, viewPath+":query", auth, store.RecordRelatedViewQuery{SkipViewDefaults: true}, http.StatusOK)
		for _, raw := range [][]byte{detailRaw, pageRaw, queryRaw} {
			for _, key := range append([]string{`"nameTemplate"`, `"recordTitle"`}, forbidden...) {
				if bytes.Contains(raw, []byte(key)) {
					t.Fatalf("runtime disclosed protected title input %s: %s", key, raw)
				}
			}
		}
		var detail store.RecordForm
		if err := json.Unmarshal(detailRaw, &detail); err != nil {
			t.Fatal(err)
		}
		if detail.DetailLayout == nil || len(detail.DetailLayout.Tabs) != 1 || len(detail.DetailLayout.Tabs[0].RelatedViews) == 0 {
			t.Fatalf("detail form omitted the configured view: %s", detailRaw)
		}
		if view := detail.DetailLayout.Tabs[0].RelatedViews[0]; view.ID != viewID || view.Name != want {
			t.Fatalf("detail form view name = %q, want %q", view.Name, want)
		}
		for _, raw := range [][]byte{pageRaw, queryRaw} {
			var page store.RecordRelatedViewPage
			if err := json.Unmarshal(raw, &page); err != nil {
				t.Fatal(err)
			}
			if page.Name != want {
				t.Fatalf("related view page name = %q, want %q", page.Name, want)
			}
		}
		return detail
	}
	anchor := createAnchor(project.ID, "初始交付", marker)
	anchorPath := projectPath + "/records/" + anchor.ID
	initial := assertRuntime(project.ID, anchor, allowedAuth, spaceV1+"初始交付 / 就绪 / "+marker)
	assertRuntime(project.ID, anchor, viewerAuth, fallback, marker, `"private-review"`)
	assertRuntime(project.ID, createAnchor(project.ID, "未填写评审", ""), allowedAuth, fallback)
	newTitle := "变更后交付"
	anchor = configurationHTTPDecode[store.Record](h, http.MethodPatch, anchorPath, admin, store.UpdateRecordInput{
		Revision: anchor.Revision, Title: &newTitle,
		Values: map[string]json.RawMessage{"phase": json.RawMessage(`"waiting"`), "private-review": json.RawMessage(`"` + changedMarker + `"`)},
	}, http.StatusOK)
	assertRuntime(project.ID, anchor, allowedAuth, spaceV1+newTitle+" / 待处理 / "+changedMarker)
	anchor = configurationHTTPDecode[store.Record](h, http.MethodPatch, anchorPath, admin, store.UpdateRecordInput{
		Revision: anchor.Revision, RoleAssignments: map[string][]string{"review-reader": {}},
	}, http.StatusOK)
	assertRuntime(project.ID, anchor, allowedAuth, fallback, changedMarker, `"private-review"`)
	anchor = configurationHTTPDecode[store.Record](h, http.MethodPatch, anchorPath, admin, store.UpdateRecordInput{
		Revision: anchor.Revision, RoleAssignments: map[string][]string{"review-reader": {allowed.ID}},
	}, http.StatusOK)

	second := publishSpace(readSpaceDraft(), spaceV2)
	assertRuntime(project.ID, anchor, allowedAuth, spaceV1+newTitle+" / 待处理 / "+changedMarker)
	preview := configurationHTTPDecode[store.ProjectTemplateCapturePreview](h, http.MethodGet,
		projectPath+"/template-capture-preview?independentDefinitions=true", admin, nil, http.StatusOK)
	assertDefinition(preview.SpaceConfiguration, spaceV1)
	template := configurationHTTPDecode[store.Template](h, http.MethodPost, templates, admin,
		store.CreateTemplateInput{ProjectID: project.ID, Name: "独立标题配置模板", DraftOnly: true, IndependentDefinitions: true,
			CapturePreviewHash: preview.PreviewHash}, http.StatusCreated)
	templatePath := templates + "/" + template.ID + "/draft"
	readTemplate := func() store.ProjectTemplateDraft {
		t.Helper()
		return configurationHTTPDecode[store.ProjectTemplateDraft](h, http.MethodGet, templatePath, admin, nil, http.StatusOK)
	}
	publishTemplate := func(draft store.ProjectTemplateDraft) store.ProjectTemplateRelease {
		t.Helper()
		return configurationHTTPDecode[store.ProjectTemplateRelease](h, http.MethodPost, templatePath+":publish", admin,
			map[string]int64{"draftRevision": draft.DraftRevision}, http.StatusOK)
	}
	captured := readTemplate()
	assertDefinition(captured.SpaceConfiguration, spaceV1)
	templateFirst := publishTemplate(captured)
	oldTemplateProject := createProject("模板旧版项目", template.ID, 0, templateFirst.Revision)
	oldTemplateAnchor := createAnchor(oldTemplateProject.ID, "模板交付", marker)
	assertRuntime(oldTemplateProject.ID, oldTemplateAnchor, allowedAuth, spaceV1+"模板交付 / 就绪 / "+marker)

	templateDraft := readTemplate()
	changed := setTitle(*templateDraft.SpaceConfiguration, templateV2)
	savedTemplate := configurationHTTPDecode[store.ProjectTemplateDraft](h, http.MethodPut, templatePath, admin,
		store.SaveProjectTemplateDraftInput{DraftRevision: templateDraft.DraftRevision, Name: template.Name, SpaceConfiguration: &changed}, http.StatusOK)
	assertDefinition(savedTemplate.SpaceConfiguration, templateV2)
	templateSecond := publishTemplate(savedTemplate)
	newTemplateProject := createProject("模板新版项目", template.ID, 0, templateSecond.Revision)
	assertRuntime(newTemplateProject.ID, createAnchor(newTemplateProject.ID, "模板交付", marker), allowedAuth, templateV2+"模板交付 / 就绪 / "+marker)
	assertRuntime(oldTemplateProject.ID, oldTemplateAnchor, allowedAuth, spaceV1+"模板交付 / 就绪 / "+marker)

	h.request(http.MethodPost, projectPath+"/configuration:adopt-space-release", admin,
		map[string]int64{"expectedRevision": initial.ConfigRevision, "releaseRevision": second.Revision}, http.StatusOK)
	assertRuntime(project.ID, anchor, allowedAuth, spaceV2+newTitle+" / 待处理 / "+changedMarker)
	assertRuntime(project.ID, anchor, viewerAuth, fallback, changedMarker, `"private-review"`)
}

package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	identitydata "github.com/AsterLabsHQ/aster-server/internal/data/identity"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestRecordRelatedViewTitleHTTPOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := workItemConfigurationHTTPDB(t, ctx)
	identity := newIdentityTestService(db)
	tenant, err := identity.CreateTenant(ctx, identitydata.CreateTenantInput{
		Slug: "view-title", Name: "关联视图标题验收", OwnerLogin: "view-title-admin", OwnerName: "视图管理员",
	})
	if err != nil {
		t.Fatal(err)
	}
	authFor := func(memberID string) string {
		t.Helper()
		actor := testworld.Actor{TenantID: tenant.TenantID, MemberID: memberID}
		credential, err := identity.IssueMemberAccessToken(ctx, identityTestSubject(t, actor), memberID, identitybiz.IssueMemberAccessTokenInput{Name: "标题验收凭据"})
		if err != nil {
			t.Fatal(err)
		}
		return "Bearer " + credential.Token
	}
	admin := authFor(tenant.MemberID)
	handler := kratoshttp.NewServer(kratoshttp.Timeout(10 * time.Second))
	if err := api.Register(handler, tenantHTTPConfig(db, api.Config{Identity: identity, Definition: newDefinitionTestService(db, identity), WorkItem: newWorkItemTestService(db)}, identity)); err != nil {
		t.Fatal(err)
	}
	server := orgHTTPTestServer(t, handler, identity, tenant.TenantID)
	defer server.Close()
	h := configurationHTTP{t, ctx, server}
	newReader := func(login, name string) identitybiz.TenantMember {
		t.Helper()
		return configurationHTTPDecode[identitybiz.TenantMember](h, http.MethodPost, "/open/v1/tenant/members", admin,
			identitybiz.CreateTenantMemberInput{Kind: "human", Login: login, Name: name}, http.StatusCreated)
	}
	allowed := newReader("title-reviewer", "评审读者")
	viewer := newReader("title-viewer", "普通读者")
	allowedAuth, viewerAuth := authFor(allowed.ID), authFor(viewer.ID)

	const projects, spaces, templates = "/open/v1/projects", "/open/v1/spaces", "/open/v1/templates"
	const viewID, fallback = "default-deliveries", "固定交付视图"
	const marker, changedMarker = "private-view-title-marker", "changed-view-title-marker"
	nameParts := func(prefix string) []configmodel.ProjectRelatedViewNamePart {
		return []configmodel.ProjectRelatedViewNamePart{{Text: prefix}, {RecordTitle: true}, {Text: " / "}, {FieldID: "phase"},
			{Text: " / "}, {FieldID: "private-review"}}
	}
	setTitle := func(config configmodel.ProjectDefinition, prefix string) configmodel.ProjectDefinition {
		view := &config.Forms[0].DetailLayout.Tabs[0].RelatedViews[0]
		view.Name, view.NameTemplate = fallback, nameParts(prefix)
		return config
	}
	assertDefinition := func(config *configmodel.ProjectDefinition, prefix string) {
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
	space := configurationHTTPDecode[definitionmodel.Space](h, http.MethodPost, spaces, admin, map[string]string{"name": "标题配置空间"}, http.StatusCreated)
	createProject := func(name, templateID string, templateRevision int64) definitionmodel.Project {
		t.Helper()
		project := configurationHTTPDecode[definitionmodel.Project](h, http.MethodPost, projects, admin,
			configmodel.CreateProjectInput{Name: name, SpaceID: space.ID, TemplateID: templateID, TemplateRevision: templateRevision}, http.StatusCreated)
		h.request(http.MethodPut, projects+"/"+project.ID+"/members/"+allowed.ID, admin, map[string]string{"role": "viewer"}, http.StatusOK)
		return project
	}
	project := createProject("工作项目", "", 0)
	projectPath := projects + "/" + project.ID
	definitionDraft := h.definitionDraft(admin, project.ID)
	saveTitle := func(config configmodel.ProjectDefinition, prefix string) configmodel.ProjectDefinitionDraft {
		t.Helper()
		draft := definitionDraft.save(setTitle(config, prefix))
		assertDefinition(&draft.Configuration, prefix)
		return draft
	}
	const projectV1, projectV2, templateV2 = "项目一版 ", "项目二版 ", "模板二版 "
	definitionDraft.publish(saveTitle(relatedViewDefaultsHTTPConfiguration(0), projectV1))
	h.request(http.MethodPut, projectPath+"/members/"+viewer.ID, admin, map[string]string{"role": "viewer"}, http.StatusOK)
	createAnchor := func(projectID, title, review string) workitembiz.WorkItemSnapshot {
		t.Helper()
		values := map[string]json.RawMessage{"phase": json.RawMessage(`"ready"`)}
		if review != "" {
			raw, err := json.Marshal(review)
			if err != nil {
				t.Fatal(err)
			}
			values["private-review"] = raw
		}
		return configurationHTTPDecode[workitembiz.WorkItemSnapshot](h, http.MethodPost, projects+"/"+projectID+"/records", admin,
			workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: title, Values: values, RoleAssignments: map[string][]string{"review-reader": {allowed.ID}}},
			http.StatusCreated)
	}
	assertRuntime := func(projectID string, record workitembiz.WorkItemSnapshot, auth, want string, forbidden ...string) workitemmodel.RecordForm {
		t.Helper()
		path := projects + "/" + projectID + "/records/" + record.ID
		viewPath := path + "/related-views/" + viewID
		detailRaw := h.request(http.MethodGet, path+"/detail-form", auth, nil, http.StatusOK)
		pageRaw := h.request(http.MethodGet, viewPath, auth, nil, http.StatusOK)
		queryRaw := h.request(http.MethodPost, viewPath+":query", auth, workitemmodel.RecordRelatedViewQuery{SkipViewDefaults: true}, http.StatusOK)
		for _, raw := range [][]byte{detailRaw, pageRaw, queryRaw} {
			for _, key := range append([]string{`"nameTemplate"`, `"recordTitle"`}, forbidden...) {
				if bytes.Contains(raw, []byte(key)) {
					t.Fatalf("runtime disclosed protected title input %s: %s", key, raw)
				}
			}
		}
		var detail workitemmodel.RecordForm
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
			var page workitembiz.RecordRelatedViewPage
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
	assertRuntime(project.ID, anchor, allowedAuth, projectV1+"初始交付 / 就绪 / "+marker)
	assertRuntime(project.ID, anchor, viewerAuth, fallback, marker, `"private-review"`)
	assertRuntime(project.ID, createAnchor(project.ID, "未填写评审", ""), allowedAuth, fallback)
	newTitle := "变更后交付"
	anchor = configurationHTTPDecode[workitembiz.WorkItemSnapshot](h, http.MethodPatch, anchorPath, admin, workitembiz.UpdateWorkItemInput{Revision: anchor.Revision, Title: &newTitle,
		Values: map[string]json.RawMessage{"phase": json.RawMessage(`"waiting"`), "private-review": json.RawMessage(`"` + changedMarker + `"`)},
	}, http.StatusOK)
	assertRuntime(project.ID, anchor, allowedAuth, projectV1+newTitle+" / 待处理 / "+changedMarker)
	anchor = configurationHTTPDecode[workitembiz.WorkItemSnapshot](h, http.MethodPatch, anchorPath, admin, workitembiz.UpdateWorkItemInput{Revision: anchor.Revision, RoleAssignments: map[string][]string{"review-reader": {}}}, http.StatusOK)
	assertRuntime(project.ID, anchor, allowedAuth, fallback, changedMarker, `"private-review"`)
	anchor = configurationHTTPDecode[workitembiz.WorkItemSnapshot](h, http.MethodPatch, anchorPath, admin, workitembiz.UpdateWorkItemInput{Revision: anchor.Revision, RoleAssignments: map[string][]string{"review-reader": {allowed.ID}}}, http.StatusOK)

	second := saveTitle(definitionDraft.read().Configuration, projectV2)
	assertRuntime(project.ID, anchor, allowedAuth, projectV1+newTitle+" / 待处理 / "+changedMarker)
	preview := configurationHTTPDecode[configmodel.ProjectTemplateCapturePreview](h, http.MethodGet,
		projectPath+"/template-capture-preview", admin, nil, http.StatusOK)
	assertDefinition(preview.Definition, projectV1)
	template := configurationHTTPDecode[configmodel.Template](h, http.MethodPost, templates, admin,
		configmodel.CreateTemplateInput{ProjectID: project.ID, Name: "标题配置模板", DraftOnly: true,
			CapturePreviewHash: preview.PreviewHash}, http.StatusCreated)
	templatePath := templates + "/" + template.ID + "/draft"
	readTemplate := func() configmodel.ProjectTemplateDraft {
		t.Helper()
		return configurationHTTPDecode[configmodel.ProjectTemplateDraft](h, http.MethodGet, templatePath, admin, nil, http.StatusOK)
	}
	publishTemplate := func(draft configmodel.ProjectTemplateDraft) configmodel.ProjectTemplateRelease {
		t.Helper()
		return configurationHTTPDecode[configmodel.ProjectTemplateRelease](h, http.MethodPost, templatePath+":publish", admin,
			map[string]int64{"draftRevision": draft.DraftRevision}, http.StatusOK)
	}
	captured := readTemplate()
	assertDefinition(captured.Definition, projectV1)
	templateFirst := publishTemplate(captured)
	oldTemplateProject := createProject("模板旧版项目", template.ID, templateFirst.Revision)
	oldTemplateAnchor := createAnchor(oldTemplateProject.ID, "模板交付", marker)
	assertRuntime(oldTemplateProject.ID, oldTemplateAnchor, allowedAuth, projectV1+"模板交付 / 就绪 / "+marker)

	templateDraft := readTemplate()
	changed := setTitle(*templateDraft.Definition, templateV2)
	savedTemplate := configurationHTTPDecode[configmodel.ProjectTemplateDraft](h, http.MethodPut, templatePath, admin,
		configmodel.SaveProjectTemplateDraftInput{DraftRevision: templateDraft.DraftRevision, Name: template.Name, Definition: &changed}, http.StatusOK)
	assertDefinition(savedTemplate.Definition, templateV2)
	templateSecond := publishTemplate(savedTemplate)
	newTemplateProject := createProject("模板新版项目", template.ID, templateSecond.Revision)
	assertRuntime(newTemplateProject.ID, createAnchor(newTemplateProject.ID, "模板交付", marker), allowedAuth, templateV2+"模板交付 / 就绪 / "+marker)
	assertRuntime(oldTemplateProject.ID, oldTemplateAnchor, allowedAuth, projectV1+"模板交付 / 就绪 / "+marker)

	definitionDraft.publish(second)
	assertRuntime(project.ID, anchor, allowedAuth, projectV2+newTitle+" / 待处理 / "+changedMarker)
	assertRuntime(project.ID, anchor, viewerAuth, fallback, changedMarker, `"private-review"`)
}

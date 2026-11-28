package store_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/api"
	"ones.local/backend/internal/store"
)

func TestSharedProjectCaptureAsEditableTemplateOverHTTPOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := repo.CreateSpace(ctx, owner, "共享定义作为独立模板")
	must(t, err)
	definition := sampleSpaceConfiguration()
	definition.Revision = 1
	const sourceTypeName = "共享缺陷"
	definition.Types[0].Name = sourceTypeName
	spaceDraft, err := repo.SaveSpaceDraft(ctx, owner, space.ID, definition)
	must(t, err)
	spaceRelease, err := repo.PublishSpaceDraft(ctx, owner, space.ID, spaceDraft.Revision)
	must(t, err)
	templateAdmin := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, templateAdmin.MemberID, "admin")
	must(t, err)

	const token = "independent-project-capture-fixture-token"
	serverFor := func(actor store.Principal) *kratoshttp.Server {
		t.Helper()
		server := kratoshttp.NewServer()
		must(t, api.Register(server, repo, api.Config{Demo: true, TenantID: actor.TenantID, MemberID: actor.MemberID, BearerToken: token}))
		return server
	}
	ownerServer := serverFor(owner)
	server := ownerServer
	send := func(method, path string, input any, status int, output any) string {
		t.Helper()
		var raw []byte
		if input != nil {
			var err error
			raw, err = json.Marshal(input)
			must(t, err)
		}
		request := httptest.NewRequest(method, "/open/v1"+path, bytes.NewReader(raw))
		request.Header.Set("Authorization", "Bearer "+token)
		if input != nil {
			request.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, response.Code, status, response.Body)
		}
		if output != nil {
			if err := json.Unmarshal(response.Body.Bytes(), output); err != nil {
				t.Fatalf("decode %s %s: %v", method, path, err)
			}
		}
		return response.Body.String()
	}

	var blank store.Project
	send(http.MethodPost, "/projects", store.CreateProjectInput{Name: "同空间的空白项目", SpaceID: space.ID}, http.StatusCreated, &blank)
	blankConfig, err := repo.Config(ctx, owner, blank.ID)
	must(t, err)
	if len(blankConfig.Types)+len(blankConfig.Modules)+len(blankConfig.Relations) != 0 || blankConfig.SpaceReleaseRevision != 0 {
		t.Fatalf("blank project inherited the shared release: %+v", blankConfig)
	}

	var source store.Project
	send(http.MethodPost, "/projects", store.CreateProjectInput{
		Name: "采用共享定义的项目", SpaceID: space.ID, SpaceReleaseRevision: spaceRelease.Revision,
	}, http.StatusCreated, &source)
	_, err = repo.CreateRecord(ctx, owner, source.ID, store.CreateRecordInput{TypeID: "bug", Title: "只留在源项目的工作项"}, "")
	must(t, err)
	view, err := repo.CreateView(ctx, owner, source.ID, store.ViewInput{Name: "项目缺陷清单", TypeID: "bug", Mode: "list", Visibility: "shared"})
	must(t, err)
	sourceConfig, err := repo.Config(ctx, owner, source.ID)
	must(t, err)
	sourceConfig.Modules = []store.Module{{ID: "bugs", Name: "项目缺陷", TypeID: "bug", DefaultViewID: view.ID}}
	_, err = repo.PublishConfig(ctx, owner, source.ID, sourceConfig)
	must(t, err)
	previewPath := "/projects/" + source.ID + "/template-capture-preview"
	var reference, independent store.ProjectTemplateCapturePreview
	send(http.MethodGet, previewPath, nil, http.StatusOK, &reference)
	send(http.MethodGet, previewPath+"?independentDefinitions=true", nil, http.StatusOK, &independent)
	if reference.IndependentDefinitions || reference.SpaceReleaseRevision != spaceRelease.Revision ||
		!independent.IndependentDefinitions || independent.SpaceID != space.ID || independent.SpaceReleaseRevision != 0 ||
		independent.SourceProjectConfigRevision != reference.SourceProjectConfigRevision || independent.PreviewHash == reference.PreviewHash ||
		independent.SpaceConfiguration == nil || independent.SpaceConfiguration.Types[0].Name != sourceTypeName {
		t.Fatalf("unexpected capture previews: reference=%+v independent=%+v", reference, independent)
	}
	projectDraftPath := "/projects/" + source.ID + "/definition-draft"
	var projectDraft, unpublished store.ProjectDefinitionDraft
	send(http.MethodGet, projectDraftPath, nil, http.StatusOK, &projectDraft)
	const unpublishedTypeName = "项目草稿中尚未发布的缺陷"
	projectDraft.Configuration.Types[0].Name = unpublishedTypeName
	send(http.MethodPut, projectDraftPath, store.SaveProjectDefinitionDraftInput{
		Revision: projectDraft.Revision, BaseProjectRevision: projectDraft.BaseProjectRevision, Configuration: projectDraft.Configuration,
	}, http.StatusOK, &unpublished)
	if unpublished.Revision != projectDraft.Revision+1 || unpublished.Configuration.Types[0].Name != unpublishedTypeName {
		t.Fatalf("fixture did not save the unpublished project draft: %+v", unpublished)
	}

	input := store.CreateTemplateInput{ProjectID: source.ID, DraftOnly: true, Name: "另存的可编辑模板", CapturePreviewHash: independent.PreviewHash}
	if body := send(http.MethodPost, "/templates", input, http.StatusConflict, nil); !strings.Contains(body, `"stale_template_capture_preview"`) {
		t.Fatalf("independent confirmation was accepted for referenced capture: %s", body)
	}
	input.IndependentDefinitions = true
	var template store.Template
	send(http.MethodPost, "/templates", input, http.StatusCreated, &template)
	if template.ID == "" || template.Revision != 0 || template.SpaceID != space.ID || !template.IndependentDefinitions {
		t.Fatalf("capture did not create an unpublished independent template: %+v", template)
	}
	templatePath := "/templates/" + template.ID + "/draft"
	var draft store.ProjectTemplateDraft
	send(http.MethodGet, templatePath, nil, http.StatusOK, &draft)
	if !draft.SpaceAuthored || draft.SpaceConfiguration == nil || draft.SpaceConfiguration.Types[0].Name != sourceTypeName ||
		draft.ProjectID != source.ID || draft.SourceProjectConfigRevision != independent.SourceProjectConfigRevision ||
		len(draft.SharedViews) != 1 || draft.SharedViews[0].SourceID != view.ID || len(draft.Configuration.Modules) != 1 {
		t.Fatalf("template draft did not retain the published configuration and provenance: %+v", draft)
	}
	recapture := store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: template.Name, ProjectID: source.ID, CapturePreviewHash: reference.PreviewHash,
	}
	if body := send(http.MethodPut, templatePath, recapture, http.StatusConflict, nil); !strings.Contains(body, `"stale_template_capture_preview"`) {
		t.Fatalf("recapture did not enforce the independent draft mode: %s", body)
	}
	recapture.CapturePreviewHash = independent.PreviewHash
	send(http.MethodPut, templatePath, recapture, http.StatusOK, &draft)

	server = serverFor(templateAdmin)
	send(http.MethodGet, previewPath+"?independentDefinitions=true", nil, http.StatusNotFound, nil)
	var availableDrafts struct {
		Items []store.ProjectTemplateDraftSummary
	}
	send(http.MethodGet, "/templates/drafts", nil, http.StatusOK, &availableDrafts)
	if len(availableDrafts.Items) != 1 || availableDrafts.Items[0].ID != template.ID ||
		availableDrafts.Items[0].ProjectID != "" || availableDrafts.Items[0].SourceProjectConfigRevision != 0 {
		t.Fatalf("draft list exposed private source metadata or omitted the new card: %+v", availableDrafts.Items)
	}
	var delegatedDraft store.ProjectTemplateDraft
	send(http.MethodGet, templatePath, nil, http.StatusOK, &delegatedDraft)
	if delegatedDraft.ProjectID != "" || delegatedDraft.SourceProjectConfigRevision != 0 || delegatedDraft.SpaceConfiguration == nil {
		t.Fatalf("template administrator got private source metadata or lost the editable definition: %+v", delegatedDraft)
	}
	const templateTypeName = "模板独立维护的缺陷"
	delegatedDraft.SpaceConfiguration.Types[0].Name = templateTypeName
	send(http.MethodPut, templatePath, store.SaveProjectTemplateDraftInput{
		DraftRevision: delegatedDraft.DraftRevision, Name: template.Name, SpaceConfiguration: delegatedDraft.SpaceConfiguration,
	}, http.StatusOK, &delegatedDraft)
	if delegatedDraft.ProjectID != "" || delegatedDraft.SourceProjectConfigRevision != 0 {
		t.Fatalf("saving the draft exposed private source metadata: %+v", delegatedDraft)
	}
	var release store.ProjectTemplateRelease
	send(http.MethodPost, templatePath+":publish", map[string]int64{"draftRevision": delegatedDraft.DraftRevision}, http.StatusOK, &release)
	if release.SourceProjectID != "" || release.SourceProjectConfigRevision != 0 {
		t.Fatalf("publishing exposed private source metadata: %+v", release)
	}
	var retried store.ProjectTemplateRelease
	send(http.MethodPost, templatePath+":publish", map[string]int64{"draftRevision": delegatedDraft.DraftRevision}, http.StatusOK, &retried)
	var spaceAudits, projectAudits int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM space_config_audit_events WHERE tenant_id = $1 AND space_id = $2 AND resource_id = $3 AND event_type = 'space.project_template_published'),
		(SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND resource_id = $3 AND event_type = 'project.template_published')`,
		owner.TenantID, space.ID, template.ID).Scan(&spaceAudits, &projectAudits))
	if retried.Revision != release.Revision || spaceAudits != 1 || projectAudits != 0 {
		t.Fatalf("publication did not use a single space audit event: release=%d retried=%d space=%d project=%d",
			release.Revision, retried.Revision, spaceAudits, projectAudits)
	}
	server = ownerServer
	storedRelease, err := repo.TemplateRelease(ctx, owner, template.ID, release.Revision)
	must(t, err)
	if storedRelease.SourceProjectID != source.ID || storedRelease.SourceProjectConfigRevision != independent.SourceProjectConfigRevision {
		t.Fatalf("publication lost the project provenance: %+v", storedRelease)
	}
	var target store.Project
	send(http.MethodPost, "/projects", store.CreateProjectInput{
		Name: "采用另存模板的新项目", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: release.Revision,
	}, http.StatusCreated, &target)
	for _, check := range []struct {
		projectID, typeName string
		records             int
	}{{source.ID, sourceTypeName, 1}, {target.ID, templateTypeName, 0}} {
		workspace, err := repo.Workspace(ctx, owner, check.projectID)
		must(t, err)
		if len(workspace.Records) != check.records || len(workspace.Types) == 0 || workspace.Types[0].Name != check.typeName {
			t.Fatalf("project %s did not retain its own snapshot: %+v", check.projectID, workspace)
		}
	}
	targetConfig, err := repo.Config(ctx, owner, target.ID)
	must(t, err)
	if targetConfig.DefinitionSource == nil || targetConfig.DefinitionSource.Kind != "project_template" ||
		targetConfig.DefinitionSource.TemplateID != template.ID || targetConfig.DefinitionSource.TemplateRevision != release.Revision {
		t.Fatalf("new project did not pin the selected template revision: %+v", targetConfig.DefinitionSource)
	}
	targetViews, err := repo.Views(ctx, owner, target.ID)
	must(t, err)
	if len(targetViews) != 1 || targetViews[0].ID == view.ID || targetViews[0].Name != view.Name ||
		len(targetConfig.Modules) != 1 || targetConfig.Modules[0].DefaultViewID != targetViews[0].ID {
		t.Fatalf("portable view and module were not instantiated together: modules=%+v views=%+v", targetConfig.Modules, targetViews)
	}
	unchanged, err := repo.SpaceDraft(ctx, owner, space.ID)
	must(t, err)
	if unchanged.Revision != spaceDraft.Revision || unchanged.Types[0].Name != sourceTypeName {
		t.Fatalf("editing the independent template changed the shared draft: %+v", unchanged)
	}
	var retainedProjectDraft store.ProjectDefinitionDraft
	send(http.MethodGet, projectDraftPath, nil, http.StatusOK, &retainedProjectDraft)
	if !reflect.DeepEqual(retainedProjectDraft, unpublished) {
		t.Fatalf("template capture or edits changed the unpublished project draft: %+v", retainedProjectDraft)
	}
}

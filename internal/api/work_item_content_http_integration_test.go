package api_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/api"
	"ones.local/backend/internal/store"
)

const (
	contentAssetType = "asset"
	contentTaskType  = "production-task"
	contentFlowID    = "production-flow"
	contentStageID   = "task-stage"
	contentStageKey  = "production-stage"
	contentNoteID    = "supervisor-note"
	contentRelation  = "asset-production"
	contentViewID    = "production-work"
	contentSourceID  = "production-tasks"
	contentStageCol  = "stage"
	contentNoteCol   = "review-note"
	contentHelpV1    = "按当前交付物选择建模或材质。"
	contentHelpV2    = "按交付物选择工序，返工仍填写原工序。"
	contentNoteHelp  = "制作主管填写本轮内部评审意见。"
)

func TestContentProductionHTTPOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	repo := store.New(workItemConfigurationHTTPDB(t, ctx))
	tenant, err := repo.CreateTenant(ctx, store.CreateTenantInput{
		Slug: "content-production", Name: "动画制作验收", AdminLogin: "studio-admin", AdminName: "制作管理员",
	})
	if err != nil {
		t.Fatal(err)
	}
	authFor := func(memberID string) string {
		t.Helper()
		token, err := repo.IssueMemberAccessToken(ctx, store.Principal{TenantID: tenant.TenantID, MemberID: memberID}, memberID,
			store.IssueMemberAccessTokenInput{Name: "content production acceptance"})
		if err != nil {
			t.Fatal(err)
		}
		return "Bearer " + token.Token
	}
	admin := authFor(tenant.Setup.MemberID)
	handler := kratoshttp.NewServer(kratoshttp.Timeout(10 * time.Second))
	if err := api.Register(handler, repo, api.Config{}); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	h := configurationHTTP{t, ctx, server}

	member := configurationHTTPDecode[store.TenantMember](h, http.MethodPost, "/open/v1/tenant/members", admin,
		store.CreateTenantMemberInput{Kind: "human", Name: "制作成员", Login: "studio-artist"}, http.StatusCreated)
	artist := authFor(member.ID)
	space := configurationHTTPDecode[store.Space](h, http.MethodPost, "/open/v1/spaces", admin,
		map[string]string{"name": "短片制作"}, http.StatusCreated)
	spaceConfigPath := "/open/v1/spaces/" + space.ID + "/configuration"
	draft := configurationHTTPDecode[store.SpaceConfiguration](h, http.MethodGet, spaceConfigPath+"/draft", admin, nil, http.StatusOK)
	if draft.Revision < 1 || len(draft.Types)+len(draft.Fields)+len(draft.Roles)+len(draft.Relations)+len(draft.Workflows)+len(draft.Forms) != 0 {
		t.Fatalf("content space must start with a blank configuration: %+v", draft)
	}
	publish := func(configuration store.SpaceConfiguration) store.SpaceRelease {
		t.Helper()
		saved := configurationHTTPDecode[store.SpaceConfiguration](h, http.MethodPut, spaceConfigPath+"/draft", admin, configuration, http.StatusOK)
		return configurationHTTPDecode[store.SpaceRelease](h, http.MethodPost, spaceConfigPath+":publish", admin,
			map[string]int64{"draftRevision": saved.Revision}, http.StatusOK)
	}
	v1 := publish(contentProductionDefinition(draft.Revision, contentHelpV1))
	const projectPath = "/open/v1/projects"
	makeProject := func(input store.CreateProjectInput) store.Project {
		t.Helper()
		project := configurationHTTPDecode[store.Project](h, http.MethodPost, projectPath, admin, input, http.StatusCreated)
		h.request(http.MethodPut, projectPath+"/"+project.ID+"/members/"+member.ID, admin, map[string]string{"role": "editor"}, http.StatusOK)
		return project
	}
	first := makeProject(store.CreateProjectInput{Name: "短片第一季", SpaceID: space.ID, SpaceReleaseRevision: v1.Revision})
	firstPath := projectPath + "/" + first.ID

	capture := configurationHTTPDecode[store.ProjectTemplateCapturePreview](h, http.MethodGet,
		firstPath+"/template-capture-preview?independentDefinitions=true", admin, nil, http.StatusOK)
	if !capture.IndependentDefinitions || capture.SpaceConfiguration == nil || len(capture.SpaceConfiguration.Types) != 2 || capture.PreviewHash == "" {
		t.Fatalf("capture omitted its authored content definitions: %+v", capture)
	}
	const templates = "/open/v1/templates"
	template := configurationHTTPDecode[store.Template](h, http.MethodPost, templates, admin, store.CreateTemplateInput{
		Name: "短片制作模板", ProjectID: first.ID, IndependentDefinitions: true, DraftOnly: true, CapturePreviewHash: capture.PreviewHash,
	}, http.StatusCreated)
	templateDraftPath := templates + "/" + template.ID + "/draft"
	templateDraft := configurationHTTPDecode[store.ProjectTemplateDraft](h, http.MethodGet, templateDraftPath, admin, nil, http.StatusOK)
	templateRelease := configurationHTTPDecode[store.ProjectTemplateRelease](h, http.MethodPost, templateDraftPath+":publish", admin,
		map[string]int64{"draftRevision": templateDraft.DraftRevision}, http.StatusOK)
	if !templateDraft.IndependentDefinitions || templateRelease.SpaceConfiguration == nil {
		t.Fatalf("captured template did not publish its own definitions: %+v", templateRelease)
	}
	second := makeProject(store.CreateProjectInput{Name: "短片第二季", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: templateRelease.Revision})
	secondPath := projectPath + "/" + second.ID

	createRecord := func(path, identity string, input store.CreateRecordInput) store.Record {
		t.Helper()
		record := configurationHTTPDecode[store.Record](h, http.MethodPost, path+"/records", identity, input, http.StatusCreated)
		if !store.ValidWorkItemID(record.ID) || record.Status != "planned" {
			t.Fatalf("content record did not use the configured identity and initial workflow: %+v", record)
		}
		return record
	}
	asset := createRecord(firstPath, artist, store.CreateRecordInput{TypeID: contentAssetType, Title: "角色资产·邮差",
		Values: map[string]json.RawMessage{"asset-family": json.RawMessage(`"character"`)}})
	otherAsset := createRecord(firstPath, admin, store.CreateRecordInput{TypeID: contentAssetType, Title: "道具资产·邮包",
		Values: map[string]json.RawMessage{"asset-family": json.RawMessage(`"prop"`)}})
	task := func(path, title, stage string, private bool) store.Record {
		t.Helper()
		values := map[string]json.RawMessage{contentStageID: json.RawMessage(`"` + stage + `"`),
			contentNoteID: json.RawMessage(`"内部制作意见"`)}
		if private {
			values["confidential"] = json.RawMessage(`true`)
		}
		return createRecord(path, admin, store.CreateRecordInput{TypeID: contentTaskType, Title: title, Values: values})
	}
	model := task(firstPath, "制作验收·邮差建模", "model", false)
	paint := task(firstPath, "制作验收·邮差材质", "paint", false)
	confidential := task(firstPath, "制作验收·保密角色建模", "model", true)
	remote := task(secondPath, "制作验收·第二季道具建模", "model", false)
	workingStatus := "in-production"
	model = configurationHTTPDecode[store.Record](h, http.MethodPatch, firstPath+"/records/"+model.ID, artist,
		store.UpdateRecordInput{Revision: model.Revision, Status: &workingStatus}, http.StatusOK)
	if model.Status != workingStatus || len(model.Values[contentNoteID]) != 0 {
		t.Fatalf("member transition did not preserve workflow and field access: %+v", model)
	}

	checkHelp := func(path string, record store.Record, help string) store.RecordForm {
		t.Helper()
		create := configurationHTTPDecode[store.RecordForm](h, http.MethodGet, path+"/record-types/"+contentTaskType+"/create-form", artist, nil, http.StatusOK)
		detail := configurationHTTPDecode[store.RecordForm](h, http.MethodGet, path+"/records/"+record.ID+"/detail-form", artist, nil, http.StatusOK)
		assertContentProductionHelp(t, create, help, false)
		assertContentProductionHelp(t, detail, help, false)
		if create.DefaultWorkflowID != contentFlowID || create.ConfigRevision != detail.ConfigRevision {
			t.Fatalf("create and detail form revisions or workflow differ unexpectedly: %+v / %+v", create, detail)
		}
		return create
	}
	firstForm := checkHelp(firstPath, model, contentHelpV1)
	secondForm := checkHelp(secondPath, remote, contentHelpV1)
	if secondForm.DefinitionSource == nil || secondForm.DefinitionSource.TemplateID != template.ID ||
		secondForm.DefinitionSource.TemplateRevision != templateRelease.Revision {
		t.Fatalf("second project did not use the captured template revision: %+v", secondForm.DefinitionSource)
	}
	adminForm := configurationHTTPDecode[store.RecordForm](h, http.MethodGet, firstPath+"/records/"+model.ID+"/detail-form", admin, nil, http.StatusOK)
	assertContentProductionHelp(t, adminForm, contentHelpV1, true)

	assertContentProductionRelatedView(h, admin, artist, first, asset, otherAsset, model, paint, confidential)
	assertContentProductionCrossProjectQuery(h, admin, artist, first, second, model, remote)

	currentDraft := configurationHTTPDecode[store.SpaceConfiguration](h, http.MethodGet, spaceConfigPath+"/draft", admin, nil, http.StatusOK)
	for i := range currentDraft.Fields {
		if currentDraft.Fields[i].ID == contentStageID {
			currentDraft.Fields[i].HelpText = contentHelpV2
		}
	}
	v2 := publish(currentDraft)
	checkHelp(firstPath, model, contentHelpV1)
	checkHelp(secondPath, remote, contentHelpV1)
	h.request(http.MethodPost, firstPath+"/configuration:adopt-space-release", admin,
		map[string]int64{"expectedRevision": firstForm.ConfigRevision, "releaseRevision": v2.Revision}, http.StatusOK)
	adopted := checkHelp(firstPath, model, contentHelpV2)
	stillPinned := checkHelp(secondPath, remote, contentHelpV1)
	if adopted.ConfigRevision <= firstForm.ConfigRevision || stillPinned.ConfigRevision != secondForm.ConfigRevision {
		t.Fatalf("project adoption did not stay within its project: first=%d second=%d", adopted.ConfigRevision, stillPinned.ConfigRevision)
	}
}

func contentProductionDefinition(revision int64, help string) store.SpaceConfiguration {
	role := "production-supervisor"
	taskFields := []store.SpaceFormField{{FieldID: contentStageID}, {FieldID: contentNoteID}, {FieldID: "confidential"}}
	detailView := store.SpaceDetailRelatedView{
		ID: contentViewID, Name: "资产制作任务",
		Sources: []store.SpaceDetailRelatedViewSource{{ID: contentSourceID, Name: "制作任务", RelationID: contentRelation, Direction: "outbound"}},
		Columns: []store.SpaceRelatedViewColumn{{Kind: "title"}, {Kind: "status"},
			{Kind: "field", ID: contentStageCol, Name: "工序", FieldKind: "select",
				Mappings: []store.SpaceRelatedViewColumnMapping{{SourceID: contentSourceID, FieldID: contentStageID}}},
			{Kind: "field", ID: contentNoteCol, Name: "内部评审", FieldKind: "text",
				Mappings: []store.SpaceRelatedViewColumnMapping{{SourceID: contentSourceID, FieldID: contentNoteID}}},
		},
		DefaultOperations: &store.RecordRelatedViewOperations{Filter: &store.RecordQueryFilter{
			FieldID: contentStageCol, Operator: "eq", Value: json.RawMessage(`"建模"`),
		}},
		Collaborators: &store.SpaceRelatedViewCollaborators{Creator: true},
	}
	return store.SpaceConfiguration{
		Revision: revision,
		Types: []store.SpaceType{
			{ID: contentAssetType, Key: contentAssetType, Name: "资产", FieldBindings: []store.SpaceFieldBinding{{FieldID: "asset-family", Required: true}},
				RoleIDs: []string{}, WorkflowIDs: []string{contentFlowID}, DefaultWorkflowID: contentFlowID, DetailFormID: "asset-detail"},
			{ID: contentTaskType, Key: contentTaskType, Name: "制作任务", RoleIDs: []string{role},
				WorkflowIDs: []string{contentFlowID}, DefaultWorkflowID: contentFlowID, CreateFormID: "task-create", DetailFormID: "task-detail",
				FieldBindings: []store.SpaceFieldBinding{{FieldID: contentStageID, Required: true},
					{FieldID: contentNoteID, ReadRoleIDs: []string{role}}, {FieldID: "confidential"}},
				VisibilityRules: []store.WorkItemVisibilityRule{{ID: "confidential-work", Name: "仅保密制作任务参与者可见", Match: "all", Participants: true,
					Conditions: []store.WorkItemVisibilityCondition{{FieldID: "confidential", Operator: "equals", Value: json.RawMessage(`true`)}},
				}},
			},
		},
		Fields: []store.SpaceField{
			{ID: "asset-family", Key: "asset-family", Name: "资产类别", Kind: "select",
				Options: []store.Option{{ID: "character", Label: "角色"}, {ID: "prop", Label: "道具"}}},
			{ID: contentStageID, Key: contentStageKey, Name: "制作工序", HelpText: help, Kind: "select",
				Options: []store.Option{{ID: "model", Label: "建模"}, {ID: "paint", Label: "材质"}}},
			{ID: contentNoteID, Key: contentNoteID, Name: "主管评审意见", HelpText: contentNoteHelp, Kind: "text"},
			{ID: "confidential", Key: "confidential", Name: "保密任务", Kind: "boolean"},
		},
		Roles: []store.SpaceRole{{ID: role, Key: role, Name: "制作主管"}},
		Relations: []store.Relation{{ID: contentRelation, Name: "资产的制作任务", ReverseName: "制作任务所属资产",
			SourceTypeID: contentAssetType, TargetTypeID: contentTaskType}},
		Workflows: []store.SpaceWorkflow{{ID: contentFlowID, Key: contentFlowID, Name: "制作流程", InitialStatusID: "planned",
			Statuses: []store.WorkflowStatus{{ID: "planned", Name: "待制作", Category: "todo"},
				{ID: "in-production", Name: "制作中", Category: "in_progress"}, {ID: "accepted", Name: "验收通过", Category: "done"}},
			Transitions: []store.SpaceWorkflowTransition{{From: "planned", To: "in-production"}, {From: "in-production", To: "accepted"}},
		}},
		Forms: []store.SpaceForm{
			{ID: "task-create", Key: "task-create", Name: "制作任务创建", TypeID: contentTaskType, Context: "create", Fields: taskFields},
			{ID: "task-detail", Key: "task-detail", Name: "制作任务详情", TypeID: contentTaskType, Context: "detail", Fields: slices.Clone(taskFields)},
			{ID: "asset-detail", Key: "asset-detail", Name: "资产详情", TypeID: contentAssetType, Context: "detail",
				Fields: []store.SpaceFormField{{FieldID: "asset-family"}},
				DetailLayout: &store.SpaceDetailLayout{Tabs: []store.SpaceDetailTab{{ID: "production", Name: "制作",
					Groups:       []store.SpaceDetailGroup{{ID: "asset-data", Name: "资产信息", FieldIDs: []string{"asset-family"}}},
					RelatedViews: []store.SpaceDetailRelatedView{detailView},
				}}},
			},
		},
	}
}

func assertContentProductionHelp(t *testing.T, form store.RecordForm, expected string, noteAllowed bool) {
	t.Helper()
	stage := slices.IndexFunc(form.Fields, func(field store.RecordFormField) bool { return field.ID == contentStageID })
	note := slices.IndexFunc(form.Fields, func(field store.RecordFormField) bool { return field.ID == contentNoteID })
	if stage < 0 || form.Fields[stage].HelpText != expected || !form.Fields[stage].Required ||
		(note >= 0) != noteAllowed || (note >= 0 && form.Fields[note].HelpText != contentNoteHelp) {
		t.Fatalf("incorrect %s field help or protected-field availability: %+v", form.Context, form.Fields)
	}
}

func assertContentProductionRelatedView(h configurationHTTP, admin, artist string, project store.Project,
	asset, otherAsset, model, paint, confidential store.Record) {
	h.t.Helper()
	projectPath := "/open/v1/projects/" + project.ID
	assetPath := projectPath + "/records/" + asset.ID
	viewPath := assetPath + "/related-views/" + contentViewID
	selector := url.Values{"viewId": {contentViewID}, "sourceId": {contentSourceID}, "search": {"制作验收"}}
	candidates := configurationHTTPDecode[store.RecordLinkCandidatePage](h, http.MethodGet, assetPath+"/link-candidates?"+selector.Encode(), artist, nil, http.StatusOK)
	if len(candidates.Items) != 1 || candidates.Items[0].ID != model.ID || candidates.NextCursor != "" ||
		candidates.FormID != "asset-detail" || candidates.AnchorRevision != asset.Revision {
		h.t.Fatalf("candidate view exposed out-of-scope tasks or omitted its guard: %+v", candidates)
	}
	attachments := configurationHTTPDecode[struct {
		Items []struct {
			store.RelatedViewAttachTarget
			RelationID string `json:"relationId"`
		} `json:"items"`
	}](h, http.MethodPost, viewPath+"/sources/"+contentSourceID+":attach", artist, map[string]any{
		"items": []store.RelatedViewAttachTarget{{ProjectID: project.ID, RecordID: model.ID}},
		"localGuard": map[string]any{"expectedConfigRevision": candidates.ConfigRevision,
			"expectedFormId": candidates.FormID, "expectedAnchorRevision": candidates.AnchorRevision},
	}, http.StatusOK)
	if len(attachments.Items) != 1 || attachments.Items[0].RecordID != model.ID || attachments.Items[0].RelationID != contentRelation {
		h.t.Fatalf("configured asset relation did not attach the selected task: %+v", attachments)
	}
	for _, item := range []store.Record{paint, confidential} {
		h.request(http.MethodPost, projectPath+"/links", admin,
			store.CreateLinkInput{RelationID: contentRelation, SourceID: asset.ID, TargetID: item.ID}, http.StatusCreated)
	}
	h.expectProblem(http.MethodGet, projectPath+"/records/"+confidential.ID, artist, nil, http.StatusNotFound, "record_not_found")
	page := configurationHTTPDecode[store.RecordRelatedViewPage](h, http.MethodGet, viewPath, artist, nil, http.StatusOK)
	if len(page.Items) != 1 || page.Items[0].RecordID != model.ID || !page.DefaultsApplied || page.SettingsApplied ||
		page.Items[0].DisplayValues[contentStageCol] != "建模" || page.Items[0].Values[contentNoteCol] != nil ||
		slices.ContainsFunc(page.Columns, func(column store.RecordRelatedViewColumn) bool { return column.ID == contentNoteCol }) {
		h.t.Fatalf("member view did not enforce authored defaults and field/record access: %+v", page)
	}
	adminPage := configurationHTTPDecode[store.RecordRelatedViewPage](h, http.MethodGet, viewPath, admin, nil, http.StatusOK)
	if len(adminPage.Items) != 2 || !slices.ContainsFunc(adminPage.Items, func(item store.RecordRelatedViewItem) bool {
		return item.RecordID == confidential.ID && string(item.Values[contentNoteCol]) == `"内部制作意见"`
	}) {
		h.t.Fatalf("administrator could not see the linked confidential task and protected field: %+v", adminPage)
	}

	settings := configurationHTTPDecode[store.RecordRelatedViewSettings](h, http.MethodGet, viewPath+"/settings", artist, nil, http.StatusOK)
	if !settings.CanEdit || settings.HasOverride || settings.Revision != 0 {
		h.t.Fatalf("asset creator did not inherit collaborator settings: %+v", settings)
	}
	title, err := json.Marshal(paint.Title)
	if err != nil {
		h.t.Fatal(err)
	}
	operations := &store.RecordRelatedViewOperations{Filter: &store.RecordQueryFilter{FieldID: "title", Operator: "eq", Value: title}}
	saved := configurationHTTPDecode[store.RecordRelatedViewSettings](h, http.MethodPut, viewPath+"/settings", artist,
		store.RecordRelatedViewSettingsInput{ExpectedConfigRevision: settings.ConfigRevision, ExpectedFormID: settings.FormID,
			ExpectedRevision: settings.Revision, Operations: operations}, http.StatusOK)
	page = configurationHTTPDecode[store.RecordRelatedViewPage](h, http.MethodGet, viewPath, artist, nil, http.StatusOK)
	if !saved.HasOverride || !page.SettingsApplied || page.DefaultsApplied || page.SettingsRevision != saved.Revision ||
		len(page.Items) != 1 || page.Items[0].RecordID != paint.ID {
		h.t.Fatalf("record instance did not use the collaborator's saved view: %+v / %+v", saved, page)
	}
	otherPath := projectPath + "/records/" + otherAsset.ID + "/related-views/" + contentViewID
	other := configurationHTTPDecode[store.RecordRelatedViewSettings](h, http.MethodGet, otherPath+"/settings", artist, nil, http.StatusOK)
	if other.CanEdit || other.HasOverride || other.Revision != 0 {
		h.t.Fatalf("another asset inherited instance settings or creator privileges: %+v", other)
	}
	h.expectProblem(http.MethodPut, otherPath+"/settings", artist, store.RecordRelatedViewSettingsInput{
		ExpectedConfigRevision: other.ConfigRevision, ExpectedFormID: other.FormID, ExpectedRevision: other.Revision, Operations: operations,
	}, http.StatusForbidden, "related_view_settings_forbidden")
}

func assertContentProductionCrossProjectQuery(h configurationHTTP, admin, artist string, first, second store.Project, local, remote store.Record) {
	h.t.Helper()
	const queryPath = "/open/v1/records:query"
	query := store.CrossProjectRecordQueryInput{
		Limit: 1, Shared: &store.CrossProjectRecordSharedCriteria{TypeKeys: []string{contentTaskType}, Search: "制作验收",
			Filter: &store.CrossSpaceRelatedViewFilter{FieldKey: contentStageKey, FieldKind: "select", Operator: "eq", Value: json.RawMessage(`"建模"`)},
		},
	}
	for _, project := range []store.Project{first, second} {
		query.Projects = append(query.Projects, store.CrossRecordProjectQuery{ProjectID: project.ID,
			Query: store.RecordQueryInput{FieldIDs: &[]string{contentStageID, contentNoteID}}})
	}
	read := func(auth string, editor bool) store.CrossProjectRecordQueryInput {
		h.t.Helper()
		input := query
		continuation := query
		expected := []struct{ recordID, projectID string }{{remote.ID, second.ID}, {local.ID, first.ID}}
		for i, want := range expected {
			page := configurationHTTPDecode[store.CrossProjectRecordQueryPage](h, http.MethodPost, queryPath, auth, input, http.StatusOK)
			if len(page.Items) != 1 || len(page.ProjectRevisions) != 2 || (page.NextCursor != "") != (i == 0) {
				h.t.Fatalf("unexpected production query page %d: %+v", i+1, page)
			}
			item := page.Items[0]
			if item.ID != want.recordID || item.ProjectID != want.projectID || item.TypeID != contentTaskType ||
				item.CanEdit != editor || len(item.Values) != 1 || string(item.Values[contentStageID]) != `"model"` {
				h.t.Fatalf("incorrect production work item or field projection: %+v", item)
			}
			input.Cursor = page.NextCursor
			if i == 0 {
				continuation.Cursor = page.NextCursor
			}
		}
		return continuation
	}
	read(artist, true)
	scopes := []string{store.ApplicationScopeWorkItemsRead}
	application := configurationHTTPDecode[store.Application](h, http.MethodPost, "/open/v1/applications", admin,
		store.CreateApplicationInput{Name: "制作排期读取", Visibility: "private", Scopes: scopes}, http.StatusCreated)
	install := configurationHTTPDecode[store.ApplicationInstallationCredential](h, http.MethodPost, "/open/v1/application-installations", admin,
		store.InstallApplicationInput{ApplicationID: application.ID, Scopes: scopes}, http.StatusCreated)
	grants := "/open/v1/application-installations/" + install.Installation.ID + "/projects/"
	for _, project := range []store.Project{first, second} {
		h.request(http.MethodPut, grants+project.ID, admin, map[string]string{"role": "viewer"}, http.StatusOK)
	}
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(install.ClientID+":"+install.ClientSecret))
	token := configurationHTTPDecode[store.ApplicationAccessToken](h, http.MethodPost, "/oauth/token", basic,
		url.Values{"grant_type": {"client_credentials"}, "scope": {store.ApplicationScopeWorkItemsRead}}, http.StatusOK)
	app := "Bearer " + token.AccessToken
	continuation := read(app, false)
	h.request(http.MethodDelete, grants+second.ID, admin, nil, http.StatusNoContent)
	for _, input := range []store.CrossProjectRecordQueryInput{query, continuation} {
		h.expectProblem(http.MethodPost, queryPath, app, input, http.StatusNotFound, "project_not_found")
	}
}

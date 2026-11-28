package store_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestIndependentCaptureOfLegacyProjectOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	projectAdmin := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	home, err := repo.CreateSpace(ctx, owner, "独立采集的所属空间")
	must(t, err)
	source, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "旧式软件项目", SpaceID: home.ID, TemplateID: "software"})
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, home.ID, projectAdmin.MemberID, "member")
	must(t, err)
	_, err = repo.SetProjectMember(ctx, owner, source.ID, projectAdmin.MemberID, "admin")
	must(t, err)
	view, err := repo.CreateView(ctx, owner, source.ID, store.ViewInput{
		Name: "待规划需求视图", TypeID: "requirement", Mode: "list", Visibility: "shared", StatusID: "backlog",
	})
	must(t, err)
	config, err := repo.Config(ctx, owner, source.ID)
	must(t, err)
	for i := range config.Modules {
		if config.Modules[i].TypeID == "requirement" {
			config.Modules[i].DefaultViewID = view.ID
		}
	}
	config, err = repo.PublishConfig(ctx, owner, source.ID, config)
	must(t, err)
	installation := installStatusAutomationApp(t, repo, owner, source)
	const transition, collection = "legacy-transition", "legacy-collection"
	_, err = repo.PutAutomationRule(ctx, owner, source.ID, transition, store.AutomationRuleInput{
		Name: "旧工作流流转", InstallationID: installation.Installation.ID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: "work_item.created", TypeID: "requirement"},
		Action:  store.AutomationAction{Kind: "transition_status", FromStatusID: "backlog", ToStatusID: "review"},
	})
	must(t, err)
	_, err = repo.PutAutomationRule(ctx, owner, source.ID, collection, store.AutomationRuleInput{
		Name: "旧工作流集合状态", InstallationID: installation.Installation.ID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: "automation.collection_scheduled", TypeID: "requirement", Collection: &store.AutomationCollectionSchedule{
			Frequency: "day", Every: 1, StartDate: "2026-01-01", LocalTime: "09:00", TimeZone: "UTC",
			Filters: []store.AutomationCollectionFilter{{Kind: "status", Operator: "in", StatusIDs: []string{"backlog"}}},
		}},
		Action: store.AutomationAction{Kind: "send_notification", Recipient: "record_assignees", Message: "请查看待规划需求"},
	})
	must(t, err)

	legacy, err := repo.PreviewProjectTemplateCapture(ctx, owner, source.ID, false)
	must(t, err)
	if legacy.IndependentDefinitions || legacy.SpaceID != "" || legacy.SpaceConfiguration != nil ||
		len(legacy.Configuration.AutomationTemplates) != 2 || len(legacy.SharedViews) != 1 {
		t.Fatalf("default capture changed the legacy source contract: %+v", legacy)
	}
	_, err = repo.PreviewProjectTemplateCapture(ctx, projectAdmin, source.ID, false)
	must(t, err)
	_, err = repo.PreviewProjectTemplateCapture(ctx, projectAdmin, source.ID, true)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")

	preview, err := repo.PreviewProjectTemplateCapture(ctx, owner, source.ID, true)
	must(t, err)
	if !preview.IndependentDefinitions || preview.SpaceID != home.ID || preview.SpaceReleaseRevision != 0 || preview.SpaceConfiguration == nil ||
		preview.SourceProjectConfigRevision != config.Revision || preview.PreviewHash == legacy.PreviewHash ||
		!reflect.DeepEqual(preview.SharedViews, legacy.SharedViews) || len(preview.Configuration.TaskTemplates) != 1 ||
		len(preview.SpaceConfiguration.Relations) != len(config.Relations) {
		t.Fatalf("independent capture lost legacy portable data or retained its legacy scope: %+v", preview)
	}
	index := slices.IndexFunc(preview.SpaceConfiguration.Types, func(kind store.SpaceType) bool { return kind.ID == "requirement" })
	if index < 0 || preview.SpaceConfiguration.Types[index].DefaultWorkflowID == "" {
		t.Fatalf("legacy type was not bound to a named status workflow: %+v", preview.SpaceConfiguration)
	}
	workflowID := preview.SpaceConfiguration.Types[index].DefaultWorkflowID
	checkPresets := func(presets []store.AutomationTemplate) {
		t.Helper()
		if len(presets) != 2 {
			t.Fatalf("capture dropped previously valid automation presets: %+v", presets)
		}
		for _, preset := range presets {
			switch preset.ID {
			case transition:
				if preset.Action.WorkflowID != workflowID || preset.Action.FromStatusID != "backlog" || preset.Action.ToStatusID != "review" {
					t.Fatalf("legacy transition no longer targets its converted status flow: %+v", preset)
				}
			case collection:
				if preset.Trigger.Collection == nil || len(preset.Trigger.Collection.Filters) != 1 ||
					preset.Trigger.Collection.Filters[0].WorkflowID != workflowID {
					t.Fatalf("legacy status filter no longer targets its converted status flow: %+v", preset)
				}
			default:
				t.Fatalf("unexpected preset: %+v", preset)
			}
		}
	}
	checkPresets(preview.Configuration.AutomationTemplates)
	_, err = repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		ProjectID: source.ID, Name: "直接发布的独立采集", IndependentDefinitions: true,
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_template_source")
	_, err = repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		ProjectID: source.ID, Name: "确认摘要来自旧模式", IndependentDefinitions: true, DraftOnly: true, CapturePreviewHash: legacy.PreviewHash,
	})
	requireDomainError(t, err, http.StatusConflict, "stale_template_capture_preview")
	created, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		ProjectID: source.ID, Name: "独立软件模板", IndependentDefinitions: true, DraftOnly: true, CapturePreviewHash: preview.PreviewHash,
	})
	must(t, err)
	draft, err := repo.TemplateDraft(ctx, owner, created.ID)
	must(t, err)
	if draft.SpaceID != home.ID || draft.ProjectID != source.ID || draft.Revision != 0 || !draft.IndependentDefinitions ||
		!reflect.DeepEqual(draft.Configuration, preview.Configuration) || !reflect.DeepEqual(draft.SpaceConfiguration, preview.SpaceConfiguration) ||
		!reflect.DeepEqual(draft.SharedViews, preview.SharedViews) {
		t.Fatalf("draft diverged from the confirmed independent capture: %+v", draft)
	}
	other, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "另一空间的旧项目", TemplateID: "software"})
	must(t, err)
	_, err = repo.SaveTemplateDraft(ctx, owner, created.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, ProjectID: other.ID, Name: created.Name,
	})
	requireDomainError(t, err, http.StatusBadRequest, "template_source_scope_mismatch")
	draft, err = repo.SaveTemplateDraft(ctx, owner, created.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, ProjectID: source.ID, Name: created.Name, CapturePreviewHash: preview.PreviewHash,
	})
	must(t, err)
	published, err := repo.PublishTemplateDraft(ctx, owner, created.ID, draft.DraftRevision)
	must(t, err)
	checkPresets(published.Configuration.AutomationTemplates)
	parts := []string{"modules", "taskTemplates", "sharedViews", "automationTemplates"}
	adopted, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "使用独立采集模板的项目", SpaceID: home.ID, TemplateID: created.ID, TemplateRevision: published.Revision, TemplateParts: &parts,
	})
	must(t, err)
	adoptedConfig, err := repo.Config(ctx, owner, adopted.ID)
	must(t, err)
	checkPresets(adoptedConfig.AutomationTemplates)
	item, err := repo.CreateRecord(ctx, owner, adopted.ID, store.CreateRecordInput{TypeID: "requirement", Title: "通过采集初始化的需求"}, "")
	must(t, err)
	if item.WorkflowID != workflowID || item.Status != "backlog" || adoptedConfig.DefinitionSource == nil ||
		adoptedConfig.DefinitionSource.TemplateID != created.ID || adoptedConfig.DefinitionSource.TemplateRevision != published.Revision {
		t.Fatalf("adoption failed to pin the copied workflow and release: item=%+v config=%+v", item, adoptedConfig)
	}
	current, err := repo.Config(ctx, owner, source.ID)
	must(t, err)
	if !reflect.DeepEqual(current, config) {
		t.Fatalf("capture affected the source project: %+v", current)
	}
}

func TestIndependentCaptureRejectsConflictingLegacyFieldKeysOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "旧项目中的重复字段键"})
	must(t, err)
	_, err = repo.PublishConfig(ctx, owner, project.ID, store.ProjectConfig{Revision: 1, Types: []store.Type{
		{ID: "request", Key: "request", Name: "需求", Fields: []store.Field{{ID: "request_title", Key: "subject", Name: "需求名称", Kind: "text"}}},
		{ID: "contract", Key: "contract", Name: "合同", Fields: []store.Field{{ID: "contract_title", Key: "subject", Name: "合同名称", Kind: "text"}}},
	}})
	must(t, err)
	_, err = repo.PreviewProjectTemplateCapture(ctx, owner, project.ID, false)
	must(t, err)
	_, err = repo.PreviewProjectTemplateCapture(ctx, owner, project.ID, true)
	requireDomainError(t, err, http.StatusConflict, "space_import_field_conflict")
	_, err = repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		ProjectID: project.ID, Name: "保留冲突诊断", IndependentDefinitions: true, DraftOnly: true,
	})
	requireDomainError(t, err, http.StatusConflict, "space_import_field_conflict")
}

package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestWorkTimeTrackingConfigurationOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.New(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := repo.CreateSpace(ctx, admin, "实际工时配置")
	must(t, err)
	definition := nodeFlowConfiguration()
	definition.Types[0].WorkTimeTracking = "not-a-mode"
	_, err = repo.SaveSpaceDraft(ctx, admin, space.ID, definition)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_work_time_tracking")
	definition.Types[0].WorkTimeTracking = store.WorkTimeTrackingNode
	definition.Workflows[0].NodeFlow.Nodes[1].TimeTrackingDisabled = true
	definition.Types = append(definition.Types,
		store.SpaceType{ID: "task", Key: "task", Name: "子任务", IsTask: true, WorkTimeTracking: store.WorkTimeTrackingWorkItem},
		store.SpaceType{ID: "notes", Key: "notes", Name: "资料", WorkTimeTracking: store.WorkTimeTrackingDisabled})
	firstRelease := publishAccessPolicyRelease(t, repo, admin, space.ID, definition)
	project, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{
		Name: "项目工时规则", SpaceID: space.ID, SpaceReleaseRevision: firstRelease.Revision,
	})
	must(t, err)
	createDelivery := func(projectID, name string) store.Record {
		t.Helper()
		item, err := repo.CreateRecord(ctx, admin, projectID, store.CreateRecordInput{TypeID: "delivery", Title: name,
			RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "developer": {admin.MemberID}, "qa": {admin.MemberID}},
		}, "")
		must(t, err)
		return item
	}
	assertScope := func(projectID, typeID, want string) {
		t.Helper()
		schema, err := repo.ProjectRecordSchema(ctx, admin, projectID)
		must(t, err)
		index := slices.IndexFunc(schema.Types, func(kind store.RecordSchemaType) bool { return kind.ID == typeID })
		if index < 0 || schema.Types[index].WorkTimeTracking != want {
			t.Fatalf("unexpected published work time schema for %s: %+v", typeID, schema.Types)
		}
	}
	assertScope(project.ID, "delivery", store.WorkTimeTrackingNode)
	assertScope(project.ID, "task", store.WorkTimeTrackingWorkItem)
	assertScope(project.ID, "notes", store.WorkTimeTrackingDisabled)
	item := createDelivery(project.ID, "旧流程版本")
	child, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "task", Title: "任务", OwnerID: item.ID}, "")
	must(t, err)
	notes, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "notes", Title: "资料"}, "")
	must(t, err)
	logTime := func(projectID, recordID, node, key string) (store.WorkTimeEntry, error) {
		t.Helper()
		return repo.CreateWorkTimeEntry(ctx, admin, projectID, recordID, store.CreateWorkTimeEntryInput{
			WorkDate: "2026-12-01", Minutes: 30, NodeID: node,
		}, key)
	}
	entry, err := logTime(project.ID, item.ID, "intake", "first-node")
	must(t, err)
	_, err = logTime(project.ID, item.ID, "build", "disabled-node")
	requireDomainError(t, err, http.StatusForbidden, "work_time_tracking_disabled")
	_, err = logTime(project.ID, item.ID, "", "record-disallowed")
	requireDomainError(t, err, http.StatusForbidden, "work_time_tracking_disabled")
	_, err = logTime(project.ID, child.ID, "", "task-allowed")
	must(t, err)
	_, err = logTime(project.ID, child.ID, "intake", "task-node-disallowed")
	requireDomainError(t, err, http.StatusForbidden, "work_time_tracking_disabled")
	_, err = logTime(project.ID, notes.ID, "", "disabled-type")
	requireDomainError(t, err, http.StatusForbidden, "work_time_tracking_disabled")

	base, err := repo.Config(ctx, admin, project.ID)
	must(t, err)
	for i, kind := range base.Types {
		if kind.ID == "delivery" {
			base.Types[i].WorkTimeTracking = store.WorkTimeTrackingAll
		}
	}
	_, err = repo.PublishConfig(ctx, admin, project.ID, base)
	requireStatus(t, err, http.StatusConflict)
	for i := range base.Types {
		base.Types[i].WorkTimeTracking = ""
	}
	base, err = repo.PublishConfig(ctx, admin, project.ID, base)
	must(t, err)
	assertScope(project.ID, "delivery", store.WorkTimeTrackingNode)

	capture, err := repo.PreviewProjectTemplateCapture(ctx, admin, project.ID, true)
	must(t, err)
	template, err := repo.CreateTemplate(ctx, admin, store.CreateTemplateInput{
		ProjectID: project.ID, Name: "保留工时规则的模板", DraftOnly: true, IndependentDefinitions: true, CapturePreviewHash: capture.PreviewHash,
	})
	must(t, err)
	templateDraft, err := repo.TemplateDraft(ctx, admin, template.ID)
	must(t, err)
	templateRelease, err := repo.PublishTemplateDraft(ctx, admin, template.ID, templateDraft.DraftRevision)
	must(t, err)
	fromTemplate, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{
		Name: "模板实例", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: templateRelease.Revision,
	})
	must(t, err)
	assertScope(fromTemplate.ID, "delivery", store.WorkTimeTrackingNode)
	templateItem := createDelivery(fromTemplate.ID, "模板中的节点")
	_, err = logTime(fromTemplate.ID, templateItem.ID, "build", "template-node")
	requireDomainError(t, err, http.StatusForbidden, "work_time_tracking_disabled")

	next, err := repo.SpaceDraft(ctx, admin, space.ID)
	must(t, err)
	for i := range next.Types {
		if next.Types[i].ID == "delivery" {
			next.Types[i].WorkTimeTracking = store.WorkTimeTrackingAll
		}
	}
	next.Workflows[0].NodeFlow.Nodes[1].TimeTrackingDisabled = false
	secondRelease := publishAccessPolicyRelease(t, repo, admin, space.ID, next)
	_, err = logTime(project.ID, item.ID, "", "before-adoption")
	requireDomainError(t, err, http.StatusForbidden, "work_time_tracking_disabled")
	adopted, err := repo.AdoptProjectSpaceRelease(ctx, admin, project.ID, base.Revision, secondRelease.Revision)
	must(t, err)
	assertScope(project.ID, "delivery", store.WorkTimeTrackingAll)
	_, err = logTime(project.ID, item.ID, "", "after-adoption")
	must(t, err)
	_, err = logTime(project.ID, item.ID, "build", "old-pin-remains-disabled")
	requireDomainError(t, err, http.StatusForbidden, "work_time_tracking_disabled")
	newItem := createDelivery(project.ID, "新流程版本")
	_, err = logTime(project.ID, newItem.ID, "build", "new-pin-allows")
	must(t, err)

	projectDraft, err := repo.ProjectDefinitionDraft(ctx, admin, project.ID)
	must(t, err)
	for i := range projectDraft.Configuration.Types {
		if projectDraft.Configuration.Types[i].ID == "delivery" {
			projectDraft.Configuration.Types[i].WorkTimeTracking = store.WorkTimeTrackingDisabled
		}
	}
	projectDraft, err = repo.SaveProjectDefinitionDraft(ctx, admin, project.ID, store.SaveProjectDefinitionDraftInput{
		Revision: projectDraft.Revision, BaseProjectRevision: adopted.Revision, Configuration: projectDraft.Configuration,
	})
	must(t, err)
	_, err = repo.PublishProjectDefinitionDraft(ctx, admin, project.ID, store.PublishProjectDefinitionDraftInput{
		Revision: projectDraft.Revision, BaseProjectRevision: projectDraft.BaseProjectRevision,
	})
	must(t, err)
	assertScope(project.ID, "delivery", store.WorkTimeTrackingDisabled)
	assertScope(fromTemplate.ID, "delivery", store.WorkTimeTrackingNode)
	_, err = logTime(project.ID, item.ID, "intake", "late-entry-disallowed")
	requireDomainError(t, err, http.StatusForbidden, "work_time_tracking_disabled")
	replay, err := logTime(project.ID, item.ID, "intake", "first-node")
	must(t, err)
	if replay.ID != entry.ID || replay.Revision != entry.Revision {
		t.Fatalf("disabled policy changed the original receipt: %+v", replay)
	}
	result, err := repo.UpdateWorkTimeEntry(ctx, admin, project.ID, item.ID, entry.ID, store.UpdateWorkTimeEntryInput{
		WorkDate: entry.WorkDate, Minutes: 45, Revision: entry.Revision,
	})
	must(t, err)
	if result.Revision != 2 || result.Minutes != 45 {
		t.Fatalf("cannot correct historic entry under disabled type policy: %+v", result)
	}
	_, err = repo.VoidWorkTimeEntry(ctx, admin, project.ID, item.ID, entry.ID, result.Revision)
	must(t, err)

	legacy, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{Name: "旧接口发布配置", SpaceID: space.ID})
	must(t, err)
	legacyConfig, err := repo.Config(ctx, admin, legacy.ID)
	must(t, err)
	legacyConfig.Types = []store.Type{{ID: "entry", Key: "entry", Name: "记录", WorkTimeTracking: store.WorkTimeTrackingDisabled}}
	legacyConfig, err = repo.PublishConfig(ctx, admin, legacy.ID, legacyConfig)
	must(t, err)
	assertScope(legacy.ID, "entry", store.WorkTimeTrackingDisabled)
	legacyConfig.Types[0].Name = "旧客户端改名"
	legacyConfig.Types[0].WorkTimeTracking = ""
	legacyConfig, err = repo.PublishConfig(ctx, admin, legacy.ID, legacyConfig)
	must(t, err)
	assertScope(legacy.ID, "entry", store.WorkTimeTrackingDisabled)
	legacyConfig.Types[0].WorkTimeTracking = store.WorkTimeTrackingAll
	_, err = repo.PublishConfig(ctx, admin, legacy.ID, legacyConfig)
	must(t, err)
	assertScope(legacy.ID, "entry", store.WorkTimeTrackingAll)
}

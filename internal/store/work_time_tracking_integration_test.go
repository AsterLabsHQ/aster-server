package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestWorkTimeTrackingConfigurationOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "实际工时配置")
	must(t, err)
	definition := nodeFlowConfiguration()
	definition.Types[0].WorkTimeTracking = "not-a-mode"
	_, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, definition)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_work_time_tracking")
	definition.Types[0].WorkTimeTracking = store.WorkTimeTrackingNode
	definition.Workflows[0].NodeFlow.Nodes[1].TimeTrackingDisabled = true
	definition.Types = append(definition.Types,
		store.ProjectWorkItemType{ID: "task", Key: "task", Name: "子任务", IsTask: true, WorkTimeTracking: store.WorkTimeTrackingWorkItem},
		store.ProjectWorkItemType{ID: "notes", Key: "notes", Name: "资料", WorkTimeTracking: store.WorkTimeTrackingDisabled})
	firstRelease := publishDefinitionFixture(t, repo, admin, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "项目工时规则", SpaceID: space.ID}, firstRelease.Revision)
	must(t, err)
	createDelivery := func(projectID, name string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, projectID, store.CreateRecordInput{TypeID: "delivery", Title: name,
			RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "developer": {admin.MemberID}, "qa": {admin.MemberID}},
		}, "")
		must(t, err)
		return item
	}
	assertScope := func(projectID, typeID, want string) {
		t.Helper()
		schema, err := readWorkItemProjectRecordSchema(repo, ctx, admin, projectID)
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
	child, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "task", Title: "任务", OwnerID: item.ID}, "")
	must(t, err)
	notes, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "notes", Title: "资料"}, "")
	must(t, err)
	logTime := func(projectID, recordID, node, key string) (planningfixture.WorkTimeEntry, error) {
		t.Helper()
		return store.PlanningForTest(repo).CreateWorkTimeEntry(ctx, admin, projectID, recordID, planningfixture.CreateWorkTimeEntryInput{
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

	assertScope(project.ID, "delivery", store.WorkTimeTrackingNode)

	capture, err := definitionServiceForTest(repo).PreviewProjectTemplateCapture(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{
		ProjectID: project.ID, Name: "保留工时规则的模板", DraftOnly: true, CapturePreviewHash: capture.PreviewHash,
	})
	must(t, err)
	templateDraft, err := definitionServiceForTest(repo).TemplateDraft(ctx, definitionActorForTest(admin), template.ID)
	must(t, err)
	templateRelease, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: templateDraft.DraftRevision})
	must(t, err)
	fromTemplate, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{
		Name: "模板实例", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: templateRelease.Revision,
	})
	must(t, err)
	assertScope(fromTemplate.ID, "delivery", store.WorkTimeTrackingNode)
	templateItem := createDelivery(fromTemplate.ID, "模板中的节点")
	_, err = logTime(fromTemplate.ID, templateItem.ID, "build", "template-node")
	requireDomainError(t, err, http.StatusForbidden, "work_time_tracking_disabled")

	next, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	for i := range next.Types {
		if next.Types[i].ID == "delivery" {
			next.Types[i].WorkTimeTracking = store.WorkTimeTrackingAll
		}
	}
	next.Workflows[0].NodeFlow.Nodes[1].TimeTrackingDisabled = false
	secondRelease := publishDefinitionFixture(t, repo, admin, space.ID, next)
	_, err = logTime(project.ID, item.ID, "", "before-adoption")
	requireDomainError(t, err, http.StatusForbidden, "work_time_tracking_disabled")
	base, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	adopted, err := publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, base.Revision, secondRelease.Revision)
	must(t, err)
	assertScope(project.ID, "delivery", store.WorkTimeTrackingAll)
	_, err = logTime(project.ID, item.ID, "", "after-adoption")
	must(t, err)
	_, err = logTime(project.ID, item.ID, "build", "old-pin-remains-disabled")
	requireDomainError(t, err, http.StatusForbidden, "work_time_tracking_disabled")
	newItem := createDelivery(project.ID, "新流程版本")
	_, err = logTime(project.ID, newItem.ID, "build", "new-pin-allows")
	must(t, err)

	projectDraft, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	for i := range projectDraft.Configuration.Types {
		if projectDraft.Configuration.Types[i].ID == "delivery" {
			projectDraft.Configuration.Types[i].WorkTimeTracking = store.WorkTimeTrackingDisabled
		}
	}
	projectDraft, err = definitionServiceForTest(repo).SaveProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, store.SaveProjectDefinitionDraftInput{
		Revision: projectDraft.Revision, BaseProjectRevision: adopted.Revision, Configuration: projectDraft.Configuration,
	})
	must(t, err)
	_, err = definitionServiceForTest(repo).PublishProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, store.PublishProjectDefinitionDraftInput{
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
	result, err := store.PlanningForTest(repo).UpdateWorkTimeEntry(ctx, admin, project.ID, item.ID, entry.ID, planningfixture.UpdateWorkTimeEntryInput{
		WorkDate: entry.WorkDate, Minutes: 45, Revision: entry.Revision,
	})
	must(t, err)
	if result.Revision != 2 || result.Minutes != 45 {
		t.Fatalf("cannot correct historic entry under disabled type policy: %+v", result)
	}
	_, err = store.PlanningForTest(repo).VoidWorkTimeEntry(ctx, admin, project.ID, item.ID, entry.ID, result.Revision)
	must(t, err)
}

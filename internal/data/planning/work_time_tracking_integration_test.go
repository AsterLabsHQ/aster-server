package planning_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestWorkTimeTrackingConfigurationOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "实际工时配置")
	must(t, err)
	definition := projectfixture.NodeFlowDefinition()
	definition.Types[0].WorkTimeTracking = "not-a-mode"
	_, err = projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), space.ID, definition)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_work_time_tracking")
	definition.Types[0].WorkTimeTracking = configengine.WorkTimeTrackingNode
	definition.Workflows[0].NodeFlow.Nodes[1].TimeTrackingDisabled = true
	definition.Types = append(definition.Types,
		configmodel.ProjectWorkItemType{ID: "task", Key: "task", Name: "子任务", IsTask: true, WorkTimeTracking: configengine.WorkTimeTrackingWorkItem},
		configmodel.ProjectWorkItemType{ID: "notes", Key: "notes", Name: "资料", WorkTimeTracking: configengine.WorkTimeTrackingDisabled})
	firstRelease := publishPlanTemplate(t, repo, admin, space.ID, definition)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "项目工时规则", SpaceID: space.ID, TemplateID: firstRelease.ID, TemplateRevision: firstRelease.Revision})
	must(t, err)
	createDelivery := func(projectID, name string) workitemmodel.Record {
		t.Helper()
		item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), projectID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: name,
			RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "developer": {admin.MemberID}, "qa": {admin.MemberID}},
		}, "")
		must(t, err)
		return item
	}
	assertScope := func(projectID, typeID, want string) {
		t.Helper()
		schema, err := repo.WorkItems.ProjectRecordSchema(ctx, workItemActor(admin), projectID)
		must(t, err)
		index := slices.IndexFunc(schema.Types, func(kind workitemmodel.RecordSchemaType) bool { return kind.ID == typeID })
		if index < 0 || schema.Types[index].WorkTimeTracking != want {
			t.Fatalf("unexpected published work time schema for %s: %+v", typeID, schema.Types)
		}
	}
	assertScope(project.ID, "delivery", configengine.WorkTimeTrackingNode)
	assertScope(project.ID, "task", configengine.WorkTimeTrackingWorkItem)
	assertScope(project.ID, "notes", configengine.WorkTimeTrackingDisabled)
	item := createDelivery(project.ID, "旧流程版本")
	child, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "task", Title: "任务", OwnerID: item.ID}, "")
	must(t, err)
	notes, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "notes", Title: "资料"}, "")
	must(t, err)
	logTime := func(projectID, recordID, node, key string) (planningfixture.WorkTimeEntry, error) {
		t.Helper()
		return repo.Planning.CreateWorkTimeEntry(ctx, testSubject(admin), admin.RequestID, projectID, recordID, planningfixture.CreateWorkTimeEntryInput{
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

	assertScope(project.ID, "delivery", configengine.WorkTimeTrackingNode)

	capture, err := repo.Definition.PreviewProjectTemplateCapture(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(admin), configmodel.CreateTemplateInput{
		ProjectID: project.ID, Name: "保留工时规则的模板", DraftOnly: true, CapturePreviewHash: capture.PreviewHash,
	})
	must(t, err)
	templateDraft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(admin), template.ID)
	must(t, err)
	templateRelease, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: templateDraft.DraftRevision})
	must(t, err)
	fromTemplate, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "模板实例", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: templateRelease.Revision,
	})
	must(t, err)
	assertScope(fromTemplate.ID, "delivery", configengine.WorkTimeTrackingNode)
	templateItem := createDelivery(fromTemplate.ID, "模板中的节点")
	_, err = logTime(fromTemplate.ID, templateItem.ID, "build", "template-node")
	requireDomainError(t, err, http.StatusForbidden, "work_time_tracking_disabled")

	next := readProjectDefinition(t, repo, admin, project.ID)
	for i := range next.Types {
		if next.Types[i].ID == "delivery" {
			next.Types[i].WorkTimeTracking = configengine.WorkTimeTrackingAll
		}
	}
	next.Workflows[0].NodeFlow.Nodes[1].TimeTrackingDisabled = false
	secondRelease := publishPlanTemplate(t, repo, admin, space.ID, next)
	_, err = logTime(project.ID, item.ID, "", "before-adoption")
	requireDomainError(t, err, http.StatusForbidden, "work_time_tracking_disabled")
	base, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	adopted, err := adoptPlanDefinition(ctx, repo, admin, project.ID, base.Revision, *secondRelease.Definition)
	must(t, err)
	assertScope(project.ID, "delivery", configengine.WorkTimeTrackingAll)
	_, err = logTime(project.ID, item.ID, "", "after-adoption")
	must(t, err)
	_, err = logTime(project.ID, item.ID, "build", "old-pin-remains-disabled")
	requireDomainError(t, err, http.StatusForbidden, "work_time_tracking_disabled")
	newItem := createDelivery(project.ID, "新流程版本")
	_, err = logTime(project.ID, newItem.ID, "build", "new-pin-allows")
	must(t, err)

	projectDraft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	for i := range projectDraft.Configuration.Types {
		if projectDraft.Configuration.Types[i].ID == "delivery" {
			projectDraft.Configuration.Types[i].WorkTimeTracking = configengine.WorkTimeTrackingDisabled
		}
	}
	projectDraft, err = repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: projectDraft.Revision, BaseProjectRevision: adopted.Revision, Configuration: projectDraft.Configuration,
	})
	must(t, err)
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: projectDraft.Revision, BaseProjectRevision: projectDraft.BaseProjectRevision,
	})
	must(t, err)
	assertScope(project.ID, "delivery", configengine.WorkTimeTrackingDisabled)
	assertScope(fromTemplate.ID, "delivery", configengine.WorkTimeTrackingNode)
	_, err = logTime(project.ID, item.ID, "intake", "late-entry-disallowed")
	requireDomainError(t, err, http.StatusForbidden, "work_time_tracking_disabled")
	replay, err := logTime(project.ID, item.ID, "intake", "first-node")
	must(t, err)
	if replay.ID != entry.ID || replay.Revision != entry.Revision {
		t.Fatalf("disabled policy changed the original receipt: %+v", replay)
	}
	result, err := repo.Planning.UpdateWorkTimeEntry(ctx, testSubject(admin), admin.RequestID, project.ID, item.ID, entry.ID, planningfixture.UpdateWorkTimeEntryInput{
		WorkDate: entry.WorkDate, Minutes: 45, Revision: entry.Revision,
	})
	must(t, err)
	if result.Revision != 2 || result.Minutes != 45 {
		t.Fatalf("cannot correct historic entry under disabled type policy: %+v", result)
	}
	_, err = repo.Planning.VoidWorkTimeEntry(ctx, testSubject(admin), admin.RequestID, project.ID, item.ID, entry.ID, result.Revision)
	must(t, err)
}

package planning_test

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func exerciseTaskTemplates(t *testing.T, db *sql.DB, repo *projectfixture.World, actor testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	project := createTaskTemplateProject(t, repo, actor, "需求交付流程", "software")
	preview, err := repo.Planning.TaskTemplateCatalog(ctx, planningActor(actor), project.ID)
	must(t, err)
	templates := preview.Items
	if len(templates) != 1 || templates[0].ID != "requirement_delivery" || len(templates[0].Items) != 2 {
		t.Fatalf("unexpected software task template: %+v", templates)
	}
	templateID := templates[0].ID
	config, err := repo.Definition.Config(ctx, definitionActorForTest(actor), project.ID)
	must(t, err)
	if preview.ConfigRevision != config.Revision {
		t.Fatalf("task template catalog reports revision %d, want %d", preview.ConfigRevision, config.Revision)
	}
	config.TaskTemplates[0].Items[0].DependsOn = []string{config.TaskTemplates[0].Items[1].ID}
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(actor), project.ID, projectContent(config))
	requireStatus(t, err, http.StatusBadRequest)
	config, err = repo.Definition.Config(ctx, definitionActorForTest(actor), project.ID)
	must(t, err)
	estimate := 120
	config.TaskTemplates[0].Items[0].EstimateMinutes = &estimate
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(actor), project.ID, projectContent(config))
	must(t, err)
	config.TaskTemplates = nil
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(actor), project.ID, projectContent(config))
	must(t, err)
	if len(config.TaskTemplates) != 1 {
		t.Fatalf("publishing with omitted task templates removed the existing template: %+v", config)
	}
	parent, err := repo.WorkItems.CreateRecord(ctx, workItemActor(actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "调整账单页面"}, "")
	must(t, err)
	input := planningbiz.ApplyTaskTemplateInput{AnchorDate: "2026-12-10", AssigneeIDs: []string{actor.MemberID}}
	input.ExpectedConfigRevision = &preview.ConfigRevision
	_, err = repo.Planning.ApplyTaskTemplate(ctx, planningActor(actor), project.ID, parent.ID, templateID, input)
	var stale *errs.Error
	if !errors.As(err, &stale) || stale.Status != http.StatusConflict || stale.Code != "stale_config_revision" {
		t.Fatalf("applying the expired preview got %v", err)
	}
	var applicationsBeforeRefresh int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM task_template_applications WHERE project_id = $1`,
		project.ID).Scan(&applicationsBeforeRefresh))
	if applicationsBeforeRefresh != 0 {
		t.Fatalf("stale preview wrote %d application rows", applicationsBeforeRefresh)
	}
	currentPreview, err := repo.Planning.TaskTemplateCatalog(ctx, planningActor(actor), project.ID)
	must(t, err)
	if currentPreview.ConfigRevision != config.Revision || !reflect.DeepEqual(currentPreview.Items, config.TaskTemplates) {
		t.Fatalf("updated catalog does not match the published revision: %+v", currentPreview)
	}
	input.ExpectedConfigRevision = &currentPreview.ConfigRevision
	_, err = db.ExecContext(ctx, `ALTER TABLE records ADD CONSTRAINT test_reject_template_second_item
		CHECK (title <> '测试验收') NOT VALID`)
	must(t, err)
	_, applyErr := repo.Planning.ApplyTaskTemplate(ctx, planningActor(actor), project.ID, parent.ID, templateID, input)
	_, err = db.ExecContext(ctx, `ALTER TABLE records DROP CONSTRAINT test_reject_template_second_item`)
	must(t, err)
	if applyErr == nil {
		t.Fatal("expected second task creation to fail")
	}
	projectRecords, err := repo.ProjectRecords(ctx, workItemActor(actor), project.ID)
	must(t, err)
	if len(projectRecords) != 1 || projectRecords[0].ID != parent.ID {
		t.Fatalf("failed application left partially generated tasks: %+v", projectRecords)
	}
	var emitted int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE project_id = $1
		AND event_type IN ('work_item.created', 'task_template.applied')`, project.ID).Scan(&emitted))
	if emitted != 1 {
		t.Fatalf("failed application left extra events: %d", emitted)
	}
	type applied struct {
		result planningbiz.ApplyTaskTemplateResult
		err    error
	}
	applications := make(chan applied, 2)
	for range 2 {
		go func() {
			result, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(actor), project.ID, parent.ID, templateID, input)
			applications <- applied{result, err}
		}()
	}
	a, b := <-applications, <-applications
	must(t, a.err)
	must(t, b.err)
	result := a.result
	if !reflect.DeepEqual(a.result, b.result) {
		t.Fatalf("concurrent retries returned different task batches: %+v %+v", a.result, b.result)
	}
	if len(result.Items) != 2 {
		t.Fatalf("expected two generated tasks: %+v", result)
	}
	legacyPayload, err := json.Marshal(struct {
		AnchorDate  string   `json:"anchorDate,omitempty"`
		AssigneeIDs []string `json:"assigneeIds,omitempty"`
	}{AnchorDate: input.AnchorDate, AssigneeIDs: input.AssigneeIDs})
	must(t, err)
	legacyHash := sha256.Sum256(legacyPayload)
	var storedHash []byte
	must(t, db.QueryRowContext(ctx, `SELECT request_hash FROM task_template_applications WHERE project_id = $1`,
		project.ID).Scan(&storedHash))
	if !bytes.Equal(storedHash, legacyHash[:]) {
		t.Fatal("the expected revision changed the legacy application hash")
	}
	first, second := result.Items[0], result.Items[1]
	for _, item := range result.Items {
		if item.OwnerID != parent.ID || !reflect.DeepEqual(item.AssigneeIDs, input.AssigneeIDs) ||
			item.Schedule == nil || item.Schedule.StartDate != input.AnchorDate {
			t.Fatalf("unexpected generated task: %+v", item)
		}
	}
	if len(first.PredecessorIDs) != 0 || len(second.PredecessorIDs) != 1 || second.PredecessorIDs[0] != first.ID ||
		first.Schedule.EstimateMinutes == nil || *first.Schedule.EstimateMinutes != estimate {
		t.Fatalf("wrong dependency or estimate: %+v", result)
	}
	storedSecond, err := repo.WorkItems.Record(ctx, workItemActor(actor), project.ID, second.ID)
	must(t, err)
	if !reflect.DeepEqual(storedSecond.PredecessorIDs, second.PredecessorIDs) {
		t.Fatalf("dependency missing from record read model: %+v", storedSecond)
	}
	items, err := repo.ProjectRecords(ctx, workItemActor(actor), project.ID)
	must(t, err)
	if len(items) != 3 {
		t.Fatalf("wrong records after applying the task template: %+v", items)
	}
	changedInput := input
	changedInput.AnchorDate = "2026-12-11"
	_, err = repo.Planning.ApplyTaskTemplate(ctx, planningActor(actor), project.ID, parent.ID, templateID, changedInput)
	requireStatus(t, err, http.StatusConflict)
	started, done := "in_progress", "done"
	updateSecond := workitemtx.UpdateRecordTxInput{Revision: second.Revision, Status: &started}
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(actor), project.ID, second.ID, updateSecond)
	requireStatus(t, err, http.StatusConflict)
	first, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(actor), project.ID, first.ID, workitemtx.UpdateRecordTxInput{Revision: first.Revision, Status: &started})
	must(t, err)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(actor), project.ID, first.ID, workitemtx.UpdateRecordTxInput{Revision: first.Revision, Status: &done})
	must(t, err)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(actor), project.ID, second.ID, updateSecond)
	must(t, err)
	projectTemplate, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(actor), configmodel.CreateTemplateInput{ProjectID: project.ID, Name: "交付项目模板"})
	must(t, err)
	clone, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "交付项目副本", SpaceID: project.SpaceID, TemplateID: projectTemplate.ID})
	must(t, err)
	cloneCatalog, err := repo.Planning.TaskTemplateCatalog(ctx, planningActor(actor), clone.ID)
	must(t, err)
	clonedTemplates := cloneCatalog.Items
	cloneRecords, err := repo.ProjectRecords(ctx, workItemActor(actor), clone.ID)
	must(t, err)
	if !reflect.DeepEqual(clonedTemplates, config.TaskTemplates) || len(cloneRecords) != 0 {
		t.Fatalf("project template copy should inherit task rules: %+v", clonedTemplates)
	}
	config.TaskTemplates = []configmodel.TaskTemplate{}
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(actor), project.ID, projectContent(config))
	must(t, err)
	catalog, err := repo.Planning.TaskTemplateCatalog(ctx, planningActor(actor), project.ID)
	must(t, err)
	templates = catalog.Items
	if templates == nil || len(templates) != 0 {
		t.Fatalf("expected an empty task template list after explicit clear: %+v", templates)
	}
	replay, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(actor), project.ID, parent.ID, templateID, input)
	must(t, err)
	if !reflect.DeepEqual(replay, result) {
		t.Fatalf("expected the original result after template removal: %+v", replay)
	}
	input.ExpectedConfigRevision = nil
	replay, err = repo.Planning.ApplyTaskTemplate(ctx, planningActor(actor), project.ID, parent.ID, templateID, input)
	must(t, err)
	if !reflect.DeepEqual(replay, result) {
		t.Fatalf("retry omitting the expected revision returned a different result: %+v", replay)
	}
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE project_id = $1
		AND event_type = 'task_template.applied'`, project.ID).Scan(&emitted))
	if emitted != 1 {
		t.Fatalf("expected one template applied event after replay, got %d", emitted)
	}

	content := createTaskTemplateProject(t, repo, actor, "镜头制作流程", "content")
	contentConfig, err := repo.Definition.Config(ctx, definitionActorForTest(actor), content.ID)
	must(t, err)
	contentConfig.TaskTemplates[0].Items[0].Values["task_step"] = json.RawMessage(`"not_a_step"`)
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(actor), content.ID, projectContent(contentConfig))
	requireStatus(t, err, http.StatusBadRequest)
	shot, err := repo.WorkItems.CreateRecord(ctx, workItemActor(actor), content.ID, workitemmodel.CreateWorkItemInput{TypeID: "shot", Title: "SH010"}, "")
	must(t, err)
	production, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(actor), content.ID, shot.ID, "shot_production", planningbiz.ApplyTaskTemplateInput{})
	must(t, err)
	if len(production.Items) != 2 || string(production.Items[0].Values["task_step"]) != `"animation"` ||
		string(production.Items[1].Values["task_step"]) != `"compositing"` {
		t.Fatalf("content template did not retain configured field values: %+v", production.Items)
	}
}

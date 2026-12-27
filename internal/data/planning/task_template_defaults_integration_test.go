package planning_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/attachmentfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func exerciseTaskTemplateDefaults(t *testing.T, db *sql.DB, repo *projectfixture.World, store *attachmentfixture.Store, admin testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	project := createTaskTemplateProject(t, repo, admin, "默认任务模板工作区", "")
	initial, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config, err := adoptPlanDefinition(ctx, repo, admin, project.ID, initial.Revision, configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{
			{ID: "delivery", Key: "delivery", Name: "交付项"},
			{ID: "build", Key: "build", Name: "实施任务", IsTask: true},
			{ID: "review", Key: "review", Name: "复核任务", IsTask: true,
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "evidence", Required: true}, {FieldID: "note"}}},
		},
		Fields: []configmodel.ProjectField{
			{ID: "evidence", Key: "evidence", Name: "凭证", Kind: "attachment"},
			{ID: "note", Key: "note", Name: "备注", Kind: "text"},
		},
	})
	must(t, err)
	config.TaskTemplates = []configmodel.TaskTemplate{
		{ID: "regular", Name: "常规交付", ParentTypeID: "delivery", DefaultOnCreate: true, Items: []configmodel.TaskTemplateItem{
			{ID: "build", TypeID: "build", Title: "实施交付项"},
		}},
		{ID: "with-evidence", Name: "需要凭证的交付", ParentTypeID: "delivery", Items: []configmodel.TaskTemplateItem{
			{ID: "build", TypeID: "build", Title: "整理待审材料"},
			{ID: "review", TypeID: "review", Title: "复核凭证", InputFieldIDs: []string{"evidence"}, DependsOn: []string{"build"}},
		}},
		{ID: "build-default", Name: "实施追加任务", ParentTypeID: "build", DefaultOnCreate: true, Items: []configmodel.TaskTemplateItem{
			{ID: "additional", TypeID: "build", Title: "实施追加子任务"},
		}},
	}
	config.TaskTemplates[1].DefaultOnCreate = true
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	requireDomainError(t, err, http.StatusBadRequest, "duplicate_default_task_template")
	config.TaskTemplates[1].DefaultOnCreate = false
	config.TaskTemplates[1].Items[1].InputFieldIDs = []string{"evidence", "evidence"}
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_template_input_fields")
	config.TaskTemplates[1].Items[1].InputFieldIDs = []string{"evidence"}
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)

	counts := func() [6]int {
		t.Helper()
		var totals [6]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM records WHERE tenant_id = $1 AND project_id = $2),
			(SELECT count(*) FROM task_dependencies WHERE tenant_id = $1 AND project_id = $2),
			(SELECT count(*) FROM task_template_applications WHERE tenant_id = $1 AND project_id = $2),
			(SELECT count(*) FROM idempotency_keys WHERE tenant_id = $1 AND project_id = $2 AND operation = 'create_record'),
			(SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND project_id = $2),
			(SELECT count(*) FROM event_outbox WHERE tenant_id = $1 AND project_id = $2)`, admin.TenantID, project.ID).
			Scan(&totals[0], &totals[1], &totals[2], &totals[3], &totals[4], &totals[5]))
		return totals
	}
	before := counts()
	create := workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "常规交付"}
	parent, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, create, "default-pack")
	must(t, err)
	children := requireCreatedTaskPack(t, parent, "regular", 1)
	child, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, children[0])
	must(t, err)
	if child.Title != "实施交付项" || child.OwnerID != parent.ID || child.TaskTemplateApplication != nil {
		t.Fatalf("default pack lost its parent association or recursed: %+v", child)
	}
	if after := counts(); after[0] != before[0]+2 || after[2] != before[2]+1 || after[3] != before[3]+1 {
		t.Fatalf("default creation did not write exactly one parent, one child and their receipts: before=%v after=%v", before, after)
	}
	before = counts()
	replayed, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, create, "default-pack")
	must(t, err)
	if replayed.ID != parent.ID || !slices.Equal(requireCreatedTaskPack(t, replayed, "regular", 1), children) || counts() != before {
		t.Fatalf("replaying default creation wrote or returned a different batch: %+v", replayed)
	}
	loadedParent, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, parent.ID)
	must(t, err)
	if loadedParent.TaskTemplateApplication != nil {
		t.Fatalf("normal record read returned a create-only template receipt: %+v", loadedParent.TaskTemplateApplication)
	}

	create.TaskTemplate = &workitemmodel.CreateRecordTaskTemplateInput{Skip: true}
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, create, "default-pack")
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
	skipped, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, create, "skip-pack")
	must(t, err)
	if after := counts(); skipped.TaskTemplateApplication != nil || after[0] != before[0]+1 || after[1] != before[1] || after[2] != before[2] {
		t.Fatalf("explicit skip unexpectedly instantiated children: response=%+v before=%v after=%v", skipped, before, after)
	}
	create.TaskTemplate = &workitemmodel.CreateRecordTaskTemplateInput{Skip: true, ID: "regular"}
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, create, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_task_template")

	const fileText = "需要复核的现场凭证"
	file := attachmentfixture.Upload(t, db, store, repo.WorkItems, workItemActor(admin), project.ID, "凭证.txt", []byte(fileText))
	fileValue, err := json.Marshal([]string{file.ID})
	must(t, err)
	create.Title = "交付后复核"
	create.ExpectedConfigRevision = &config.Revision
	create.TaskTemplate = &workitemmodel.CreateRecordTaskTemplateInput{ID: "with-evidence"}
	before = counts()
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, create, "override-pack")
	requireDomainError(t, err, http.StatusBadRequest, "required_field")
	if after := counts(); after != before {
		t.Fatalf("missing runtime attachment wrote parent, children, dependencies, receipts or events: before=%v after=%v", before, after)
	}
	create.TaskTemplate.ItemValues = map[string]map[string]json.RawMessage{"review": {"evidence": fileValue}}
	// Fail the batch outbox after its child attachment and application receipt have been written.
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT test_reject_auto_pack_outbox
		CHECK (event_type <> 'task_template.applied') NOT VALID`)
	must(t, err)
	_, applyErr := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, create, "override-pack")
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT test_reject_auto_pack_outbox`)
	must(t, err)
	var rejected *pgconn.PgError
	if !errors.As(applyErr, &rejected) || rejected.ConstraintName != "test_reject_auto_pack_outbox" {
		t.Fatalf("expected the late template outbox constraint to abort parent creation, got %v", applyErr)
	}
	var staged bool
	must(t, db.QueryRowContext(ctx, `SELECT state='verified' AND charge='reserved' AND NOT EXISTS (
			SELECT 1 FROM record_file_bindings WHERE (tenant_id,project_id,file_id)=($1,$2,$3)
		) FROM file_uploads WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, file.ID).Scan(&staged))
	if after := counts(); !staged || after != before {
		t.Fatalf("late failure did not restore staged attachment and transaction state: staged=%v before=%v after=%v", staged, before, after)
	}
	override, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, create, "override-pack")
	must(t, err)
	overrideChildren := requireCreatedTaskPack(t, override, "with-evidence", 2)
	built, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, overrideChildren[0])
	must(t, err)
	review, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, overrideChildren[1])
	must(t, err)
	if built.TypeID != "build" || review.TypeID != "review" || built.OwnerID != override.ID || review.OwnerID != override.ID ||
		!slices.Equal(review.PredecessorIDs, []string{built.ID}) || !bytes.Equal(review.Values["evidence"], fileValue) {
		t.Fatalf("override did not preserve the selected children, dependency and attachment: build=%+v review=%+v", built, review)
	}
	attachment, err := repo.WorkItems.DownloadWorkItemAttachment(ctx, workItemActor(admin), project.ID, review.ID, file.ID)
	must(t, err)
	if data := attachmentfixture.Download(t, attachment.Download); attachment.Attachment.ID != file.ID || string(data) != fileText {
		t.Fatalf("attachment claim did not address the generated reviewer: metadata=%+v bytes=%q", attachment.Attachment, data)
	}
	if after := counts(); after[0] != before[0]+3 || after[1] != before[1]+1 || after[2] != before[2]+1 || after[3] != before[3]+1 ||
		after[4] != before[4]+4 || after[5] != before[5]+4 {
		t.Fatalf("override did not commit one batch with exactly its records and events: before=%v after=%v", before, after)
	}
	before = counts()
	replayed, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, create, "override-pack")
	must(t, err)
	if replayed.ID != override.ID || !slices.Equal(requireCreatedTaskPack(t, replayed, "with-evidence", 2), overrideChildren) || counts() != before {
		t.Fatalf("retry did not return the original attachment-bearing children: %+v", replayed)
	}

	manualFile := attachmentfixture.Upload(t, db, store, repo.WorkItems, workItemActor(admin), project.ID, "手工凭证.txt", []byte("另一个凭证"))
	manualValue, err := json.Marshal([]string{manualFile.ID})
	must(t, err)
	apply := planningbiz.ApplyTaskTemplateInput{ExpectedConfigRevision: &config.Revision,
		ItemValues: map[string]map[string]json.RawMessage{"review": {"evidence": manualValue, "note": json.RawMessage(`"未开放为运行时输入"`)}}}
	_, err = repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, skipped.ID, "with-evidence", apply)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_template_item_values")
	if after := counts(); after != before {
		t.Fatalf("undeclared runtime input wrote records or events: before=%v after=%v", before, after)
	}
	delete(apply.ItemValues["review"], "note")
	manual, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, skipped.ID, "with-evidence", apply)
	must(t, err)
	if len(manual.Items) != 2 || manual.Items[1].OwnerID != skipped.ID || !bytes.Equal(manual.Items[1].Values["evidence"], manualValue) {
		t.Fatalf("manual application did not use the declared runtime field: %+v", manual)
	}
	before = counts()
	manualAgain, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, skipped.ID, "with-evidence", apply)
	must(t, err)
	if len(manualAgain.Items) != 2 || manualAgain.Items[1].ID != manual.Items[1].ID || counts() != before {
		t.Fatalf("manual application replay changed the original batch: %+v", manualAgain)
	}
	apply.ItemValues["review"]["evidence"] = fileValue
	_, err = repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, skipped.ID, "with-evidence", apply)
	requireDomainError(t, err, http.StatusConflict, "task_template_already_applied")

	projectTemplate, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForTest(admin), configmodel.CreateTemplateInput{ProjectID: project.ID, Name: "交付与复核蓝本"})
	must(t, err)
	clone, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "模板化交付", SpaceID: project.SpaceID, TemplateID: projectTemplate.ID, TemplateRevision: projectTemplate.Revision})
	must(t, err)
	clonedConfig, err := repo.Definition.Config(ctx, definitionActorForTest(admin), clone.ID)
	must(t, err)
	clonedPacks := make(map[string]configmodel.TaskTemplate, len(clonedConfig.TaskTemplates))
	for _, pack := range clonedConfig.TaskTemplates {
		clonedPacks[pack.ID] = pack
	}
	evidenceItems := clonedPacks["with-evidence"].Items
	if !clonedPacks["regular"].DefaultOnCreate || len(evidenceItems) != 2 || !slices.Equal(evidenceItems[1].InputFieldIDs, []string{"evidence"}) {
		t.Fatalf("project template copy lost default or runtime-input metadata: %+v", clonedConfig.TaskTemplates)
	}
	cloneParent, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), clone.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "克隆后的交付"}, "")
	must(t, err)
	requireCreatedTaskPack(t, cloneParent, "regular", 1)
	for i := range clonedConfig.TaskTemplates {
		pack := &clonedConfig.TaskTemplates[i]
		if pack.ParentTypeID == "delivery" {
			pack.DefaultOnCreate = pack.ID == "with-evidence"
		}
	}
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), clone.ID, projectContent(clonedConfig))
	must(t, err)
	cloneFile := attachmentfixture.Upload(t, db, store, repo.WorkItems, workItemActor(admin), clone.ID, "默认凭证.txt", []byte("克隆项目凭证"))
	cloneValue, err := json.Marshal([]string{cloneFile.ID})
	must(t, err)
	cloneWithInputs, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), clone.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "默认模板携带凭证",
		TaskTemplate: &workitemmodel.CreateRecordTaskTemplateInput{ItemValues: map[string]map[string]json.RawMessage{"review": {"evidence": cloneValue}}},
	}, "clone-default-inputs")
	must(t, err)
	cloneChildIDs := requireCreatedTaskPack(t, cloneWithInputs, "with-evidence", 2)
	cloneDownload, err := repo.WorkItems.DownloadWorkItemAttachment(ctx, workItemActor(admin), clone.ID, cloneChildIDs[1], cloneFile.ID)
	must(t, err)
	if cloneBytes := attachmentfixture.Download(t, cloneDownload.Download); string(cloneBytes) != "克隆项目凭证" {
		t.Fatalf("default pack did not claim its own project's runtime attachment: %q", cloneBytes)
	}

	scopes := []string{"work_items:read", "work_items:write"}
	credential := installLinkTestApplication(t, repo, admin, project, "交付应用", "editor", scopes)
	app := issueEventTestPrincipal(t, repo, credential, scopes)
	appInput := workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "应用创建交付"}
	appParent, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(app), project.ID, appInput, "app-default-pack")
	must(t, err)
	requireCreatedTaskPack(t, appParent, "regular", 1)
	before = counts()
	appInput.TaskTemplate = &workitemmodel.CreateRecordTaskTemplateInput{ID: "regular", AssigneeIDs: []string{admin.MemberID}}
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(app), project.ID, appInput, "app-never-assign")
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	if after := counts(); after != before {
		t.Fatalf("denied application assignment wrote business state or events: before=%v after=%v", before, after)
	}

	t.Run("adoption revokes application access to generated participants-only children", func(t *testing.T) {
		exerciseTaskTemplateChildVisibility(t, repo, admin)
	})
}

func requireCreatedTaskPack(t *testing.T, parent workitemmodel.Record, templateID string, childCount int) []string {
	t.Helper()
	application := parent.TaskTemplateApplication
	if application == nil || application.TemplateID != templateID || len(application.TaskIDs) != childCount {
		t.Fatalf("expected template %q with %d children on %s, got %+v", templateID, childCount, parent.ID, application)
	}
	return application.TaskIDs
}

func exerciseTaskTemplateChildVisibility(t *testing.T, repo *projectfixture.World, admin testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "任务模板可见性发布空间")
	must(t, err)
	publish := func(config configmodel.ProjectDefinition) configmodel.ProjectTemplateRelease {
		t.Helper()
		return publishPlanTemplate(t, repo, admin, space.ID, config)
	}
	first := publish(configmodel.ProjectDefinition{Revision: 1, Types: []configmodel.ProjectWorkItemType{
		{ID: "parent", Key: "parent", Name: "公开父项"},
		{ID: "child", Key: "child", Name: "可收紧权限的子项", IsTask: true},
	}})
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "任务模板可见性应用", SpaceID: space.ID, TemplateID: first.ID, TemplateRevision: first.Revision})
	must(t, err)
	config, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.TaskTemplates = []configmodel.TaskTemplate{{ID: "child-pack", Name: "子任务模板", ParentTypeID: "parent", DefaultOnCreate: true,
		Items: []configmodel.TaskTemplateItem{{ID: "child", TypeID: "child", Title: "当前可见子任务"}},
	}}
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	scopes := []string{"work_items:read", "work_items:write"}
	credential := installLinkTestApplication(t, repo, admin, project, "子项权限应用", "editor", scopes)
	app := issueEventTestPrincipal(t, repo, credential, scopes)
	catalog, err := repo.Planning.TaskTemplateCatalog(ctx, planningActor(app), project.ID)
	must(t, err)
	if len(catalog.Items) != 1 || catalog.Items[0].ID != "child-pack" {
		t.Fatalf("authorized app did not receive the public task pack: %+v", catalog)
	}
	create := workitemmodel.CreateWorkItemInput{TypeID: "parent", Title: "应用创建的父项"}
	parent, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(app), project.ID, create, "child-visibility")
	must(t, err)
	childIDs := requireCreatedTaskPack(t, parent, "child-pack", 1)
	child, err := repo.WorkItems.Record(ctx, workItemActor(app), project.ID, childIDs[0])
	must(t, err)
	title := "生成后修改的子任务"
	child, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, child.ID, workitemtx.UpdateRecordTxInput{Revision: child.Revision, Title: &title})
	must(t, err)
	replay, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(app), project.ID, parent.ID, "child-pack", planningbiz.ApplyTaskTemplateInput{})
	must(t, err)
	if len(replay.Items) != 1 || replay.Items[0].ID != child.ID || replay.Items[0].Title != title {
		t.Fatalf("application retry did not return the current task: %+v", replay.Items)
	}
	otherCredential := installLinkTestApplication(t, repo, admin, project, "另一个授权应用", "editor", scopes)
	otherApp := issueEventTestPrincipal(t, repo, otherCredential, scopes)
	_, err = repo.Planning.ApplyTaskTemplate(ctx, planningActor(otherApp), project.ID, parent.ID, "child-pack", planningbiz.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusConflict, "task_template_already_applied")
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, child.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, child.ID), true)
	must(t, err)
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(app), project.ID, create, "child-visibility")
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = repo.Planning.ApplyTaskTemplate(ctx, planningActor(app), project.ID, parent.ID, "child-pack", planningbiz.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, child.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, child.ID), false)
	must(t, err)

	draft := readProjectDefinition(t, repo, admin, project.ID)
	for i := range draft.Types {
		if draft.Types[i].ID == "child" {
			draft.Types[i].Visibility = "participants"
		}
	}
	second := publish(draft)
	_, err = adoptPlanDefinition(ctx, repo, admin, project.ID, config.Revision, *second.Definition)
	must(t, err)
	catalog, err = repo.Planning.TaskTemplateCatalog(ctx, planningActor(app), project.ID)
	must(t, err)
	if len(catalog.Items) != 0 {
		t.Fatalf("application catalog exposed a restricted child type: %+v", catalog)
	}
	catalog, err = repo.Planning.TaskTemplateCatalog(ctx, planningActor(admin), project.ID)
	must(t, err)
	if len(catalog.Items) != 1 || !catalog.Items[0].DefaultOnCreate {
		t.Fatalf("adopting child's permission removed the administrator default: %+v", catalog)
	}
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(app), project.ID, create, "child-visibility")
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(app), project.ID, create, "blocked-implicit-pack")
	requireDomainError(t, err, http.StatusNotFound, "task_template_not_found")
	create.TaskTemplate = &workitemmodel.CreateRecordTaskTemplateInput{ID: "child-pack"}
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(app), project.ID, create, "blocked-explicit-pack")
	requireDomainError(t, err, http.StatusNotFound, "task_template_not_found")
	create.TaskTemplate = &workitemmodel.CreateRecordTaskTemplateInput{Skip: true}
	skipped, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(app), project.ID, create, "blocked-explicit-pack")
	must(t, err)
	if skipped.TaskTemplateApplication != nil {
		t.Fatalf("explicit skip generated a restricted child: %+v", skipped)
	}
	_, err = repo.Planning.ApplyTaskTemplate(ctx, planningActor(app), project.ID, skipped.ID, "child-pack", planningbiz.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusNotFound, "task_template_not_found")
	projectRecords, err := repo.ProjectRecords(ctx, workItemActor(admin), project.ID)
	must(t, err)
	if len(projectRecords) != 3 {
		t.Fatalf("visibility failures wrote additional parents or child tasks: %+v", projectRecords)
	}
}

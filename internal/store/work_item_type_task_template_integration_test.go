package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestDisabledTaskTemplateTargetsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "停用子任务类型验收")
	must(t, err)
	definition := store.ProjectDefinition{
		Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "parent", Key: "parent", Name: "父事项", FieldBindings: []store.ProjectFieldBinding{{FieldID: "path"}}},
			{ID: "enabled", Key: "enabled", Name: "启用任务", IsTask: true},
			{ID: "disabled", Key: "disabled", Name: "停用任务", IsTask: true},
		},
		Fields: []store.ProjectField{{ID: "path", Key: "path", Name: "路线", Kind: "select",
			Options: []store.Option{{ID: "blocked", Label: "特定路线"}}}},
	}
	first := publishDefinitionFixture(t, repo, admin, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "生成子任务", SpaceID: space.ID}, first.Revision)
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.TaskTemplates = []store.TaskTemplate{
		{ID: "fallback", Name: "默认工序", ParentTypeID: "parent", DefaultOnCreate: true,
			Items: []store.TaskTemplateItem{{ID: "fallback-item", TypeID: "enabled", Title: "生成普通任务"}}},
		{ID: "blocked", Name: "指定工序", ParentTypeID: "parent",
			CreateCondition: &store.TaskTemplateCreateCondition{FieldID: "path", OptionID: "blocked", Priority: 1},
			Items: []store.TaskTemplateItem{
				{ID: "first", TypeID: "enabled", Title: "先生成普通任务"},
				{ID: "second", TypeID: "disabled", Title: "再生成停用任务"},
			}},
	}
	config, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	create := func(input store.CreateRecordInput) (store.Record, error) {
		input.TypeID = "parent"
		return createRecordForTest(repo, ctx, admin, project.ID, input, "")
	}
	prior, err := create(store.CreateRecordInput{Title: "存量父事项", TaskTemplate: &store.CreateRecordTaskTemplateInput{Skip: true}})
	must(t, err)
	draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	draft.Types[2].Disabled = true
	second := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, second.Revision)
	must(t, err)

	catalog, err := store.PlanningForTest(repo).TaskTemplateCatalog(ctx, admin, project.ID)
	must(t, err)
	if len(catalog.Items) != 2 || !slices.Equal(catalog.UnavailableTemplateIDs, []string{"blocked"}) {
		t.Fatalf("catalog lost the disabled recipe or failed to explain availability: %+v", catalog)
	}
	_, err = store.PlanningForTest(repo).PreviewTaskTemplateSchedule(ctx, admin, project.ID, prior.ID, "blocked",
		store.TaskTemplateScheduleInput{AnchorDate: "2026-01-01", ScheduleDirection: "forward"})
	requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")
	_, err = store.PlanningForTest(repo).ApplyTaskTemplate(ctx, admin, project.ID, prior.ID, "blocked", store.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")
	_, err = create(store.CreateRecordInput{Title: "显式套用", TaskTemplate: &store.CreateRecordTaskTemplateInput{ID: "blocked"}})
	requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")
	_, err = create(store.CreateRecordInput{Title: "命中停用工序",
		Values: map[string]json.RawMessage{"path": json.RawMessage(`"blocked"`)}})
	requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")

	var records, applied int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM records WHERE (tenant_id, project_id) = ($1, $2)),
		(SELECT count(*) FROM task_template_applications WHERE (tenant_id, project_id) = ($1, $2))`,
		admin.TenantID, project.ID).Scan(&records, &applied))
	if records != 1 || applied != 0 {
		t.Fatalf("blocked recipes left partial records or application receipts: records=%d applications=%d", records, applied)
	}
	ordinary, err := create(store.CreateRecordInput{Title: "独立默认命中"})
	must(t, err)
	if ordinary.TaskTemplateApplication == nil || ordinary.TaskTemplateApplication.TemplateID != "fallback" {
		t.Fatalf("unmatched disabled recipe prevented the default: %+v", ordinary)
	}
}

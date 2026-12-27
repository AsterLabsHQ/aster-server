package definition_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestDisabledTaskTemplateTargetsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "停用子任务类型验收")
	must(t, err)
	definition := configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "parent", Key: "parent", Name: "父事项", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "path"}}},
			{ID: "enabled", Key: "enabled", Name: "启用任务", IsTask: true},
			{ID: "disabled", Key: "disabled", Name: "停用任务", IsTask: true},
		},
		Fields: []configmodel.ProjectField{{ID: "path", Key: "path", Name: "路线", Kind: "select",
			Options: []configmodel.Option{{ID: "blocked", Label: "特定路线"}}}},
	}
	release := publishDefinitionTemplate(t, repo, admin, space.ID, definition)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "生成子任务", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision,
	})
	must(t, err)
	config, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.TaskTemplates = []configmodel.TaskTemplate{
		{ID: "fallback", Name: "默认工序", ParentTypeID: "parent", DefaultOnCreate: true,
			Items: []configmodel.TaskTemplateItem{{ID: "fallback-item", TypeID: "enabled", Title: "生成普通任务"}}},
		{ID: "blocked", Name: "指定工序", ParentTypeID: "parent",
			CreateCondition: &configmodel.TaskTemplateCreateCondition{FieldID: "path", OptionID: "blocked", Priority: 1},
			Items: []configmodel.TaskTemplateItem{
				{ID: "first", TypeID: "enabled", Title: "先生成普通任务"},
				{ID: "second", TypeID: "disabled", Title: "再生成停用任务"},
			}},
	}
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	create := func(input workitemmodel.CreateWorkItemInput) (workitemmodel.Record, error) {
		input.TypeID = "parent"
		return repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, input, "")
	}
	prior, err := create(workitemmodel.CreateWorkItemInput{Title: "存量父事项", TaskTemplate: &workitemmodel.CreateRecordTaskTemplateInput{Skip: true}})
	must(t, err)
	definition.Types[2].Disabled = true
	_, err = adoptDefinitionFixture(ctx, repo, admin, project.ID, config.Revision, definition)
	must(t, err)

	catalog, err := repo.Planning.TaskTemplateCatalog(ctx, planningActor(admin), project.ID)
	must(t, err)
	if len(catalog.Items) != 2 || !slices.Equal(catalog.UnavailableTemplateIDs, []string{"blocked"}) {
		t.Fatalf("catalog lost the disabled recipe or failed to explain availability: %+v", catalog)
	}
	_, err = repo.Planning.PreviewTaskTemplateSchedule(ctx, planningActor(admin), project.ID, prior.ID, "blocked",
		planningmodel.TaskTemplateScheduleInput{AnchorDate: "2026-01-01", ScheduleDirection: "forward"})
	requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")
	_, err = repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, prior.ID, "blocked", planningfixture.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")
	_, err = create(workitemmodel.CreateWorkItemInput{Title: "显式套用", TaskTemplate: &workitemmodel.CreateRecordTaskTemplateInput{ID: "blocked"}})
	requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")
	_, err = create(workitemmodel.CreateWorkItemInput{Title: "命中停用工序",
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
	ordinary, err := create(workitemmodel.CreateWorkItemInput{Title: "独立默认命中"})
	must(t, err)
	if ordinary.TaskTemplateApplication == nil || ordinary.TaskTemplateApplication.TemplateID != "fallback" {
		t.Fatalf("unmatched disabled recipe prevented the default: %+v", ordinary)
	}
}

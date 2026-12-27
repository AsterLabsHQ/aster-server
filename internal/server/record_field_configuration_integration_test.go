package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestTypedFieldConfigurationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, actor), "字段兼容性测试")
	must(t, err)
	draft := configmodel.ProjectDefinition{}
	draft.Fields = []configmodel.ProjectField{
		{ID: "tags", Key: "tags", Name: "标签", Kind: "multi_select", Options: []configmodel.Option{{ID: "used", Label: "已使用"}, {ID: "keep", Label: "保留"}}},
		{ID: "day", Key: "day", Name: "日期", Kind: "date"},
		{ID: "window", Key: "window", Name: "日期范围", Kind: "date_range"},
		{ID: "progress", Key: "progress", Name: "进度", Kind: "percentage"},
		{ID: "source", Key: "source", Name: "链接", Kind: "url"},
		{ID: "reviewer", Key: "reviewer", Name: "审核人", Kind: "member"},
	}
	tags := configmodel.ProjectFieldBinding{FieldID: "tags", DefaultValue: json.RawMessage(`["used", "keep"]`)}
	draft.Types = []configmodel.ProjectWorkItemType{
		{ID: "work", Key: "work", Name: "工作项", FieldBindings: []configmodel.ProjectFieldBinding{tags,
			{FieldID: "day", DefaultValue: json.RawMessage(`"2024-02-29"`)},
			{FieldID: "window", DefaultValue: json.RawMessage(`{"endDate":"2024-02-29","startDate":"2024-02-28"}`)},
			{FieldID: "progress", DefaultValue: json.RawMessage(`99.999999999999999999`)},
			{FieldID: "source", DefaultValue: json.RawMessage(`"https://example.com/results"`)},
		}},
		{ID: "task", Key: "task", Name: "子任务", IsTask: true, FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "tags"}, {FieldID: "reviewer"}}},
	}
	publish := func() configmodel.Template {
		t.Helper()
		return publishAPITestTemplate(t, repo, actor, space.ID, draft)
	}
	memberValue, err := json.Marshal(actor.MemberID)
	must(t, err)
	draft.Types[1].FieldBindings[1].DefaultValue = memberValue
	_, err = projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForAPITest(t, actor), space.ID, draft)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_field_default")
	draft.Types[1].FieldBindings[1].DefaultValue = nil
	first := publish()
	project, err := createAPITestProjectFromTemplate(t, ctx, repo, actor, configmodel.CreateProjectInput{Name: "结构化字段项目", SpaceID: space.ID}, first)
	must(t, err)
	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "work", Title: "保留历史默认值"}, "")
	must(t, err)
	var actualTags []string
	must(t, json.Unmarshal(item.Values["tags"], &actualTags))
	if !slices.Equal(actualTags, []string{"used", "keep"}) || len(item.Values["window"]) == 0 ||
		string(item.Values["progress"]) != "99.999999999999999999" {
		t.Fatalf("typed defaults lost order, range or precision: %+v", item.Values)
	}
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "work", Title: "显式空数组",
		Values: map[string]json.RawMessage{"tags": json.RawMessage(`[]`)}}, "")
	must(t, err)
	config, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, actor), project.ID)
	must(t, err)
	config.TaskTemplates = []configmodel.TaskTemplate{{ID: "pack", Name: "类型化任务", ParentTypeID: "work", Items: []configmodel.TaskTemplateItem{
		{ID: "child", TypeID: "task", Title: "执行", Values: map[string]json.RawMessage{"tags": json.RawMessage(`["keep"]`), "reviewer": memberValue}},
	}}}
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForAPITest(t, actor), project.ID, projectContent(config))
	requireDomainError(t, err, http.StatusBadRequest, "task_template_member_field_forbidden")
	delete(config.TaskTemplates[0].Items[0].Values, "reviewer")
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForAPITest(t, actor), project.ID, projectContent(config))
	must(t, err)
	draft.Types[0].FieldBindings[0].Required = true
	requiresTags := publish()
	_, err = adoptFieldTemplate(t, ctx, repo, actor, project.ID, config.Revision, requiresTags)
	requireDomainError(t, err, http.StatusConflict, "required_field_has_missing_values")
	draft.Types[0].FieldBindings[0].Required = false
	draft.Types[0].FieldBindings[0].DefaultValue = json.RawMessage(`["keep"]`)
	draft.Fields[0].Options = draft.Fields[0].Options[1:]
	noUsedOption := publish()
	_, err = adoptFieldTemplate(t, ctx, repo, actor, project.ID, config.Revision, noUsedOption)
	requireDomainError(t, err, http.StatusConflict, "option_in_use")
	draft.Types[0].FieldBindings = draft.Types[0].FieldBindings[1:]
	withoutBinding := publish()
	config, err = adoptFieldTemplate(t, ctx, repo, actor, project.ID, config.Revision, withoutBinding)
	must(t, err)
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "tags"})
	reboundWithoutOption := publish()
	_, err = adoptFieldTemplate(t, ctx, repo, actor, project.ID, config.Revision, reboundWithoutOption)
	requireDomainError(t, err, http.StatusConflict, "historical_field_incompatible")
	draft.Fields[0].Options = append(draft.Fields[0].Options, configmodel.Option{ID: "used", Label: "已使用"})
	compatible := publish()
	_, err = adoptFieldTemplate(t, ctx, repo, actor, project.ID, config.Revision, compatible)
	must(t, err)

}

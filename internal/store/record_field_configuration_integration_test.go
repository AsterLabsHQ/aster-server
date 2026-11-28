package store_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseTypedFieldConfiguration(t *testing.T, ctx context.Context, repo *store.Store, actor store.Principal) {
	space, err := repo.CreateSpace(ctx, actor, "字段兼容性测试")
	must(t, err)
	draft, err := repo.SpaceDraft(ctx, actor, space.ID)
	must(t, err)
	draft.Fields = []store.SpaceField{
		{ID: "tags", Key: "tags", Name: "标签", Kind: "multi_select", Options: []store.Option{{ID: "used", Label: "已使用"}, {ID: "keep", Label: "保留"}}},
		{ID: "day", Key: "day", Name: "日期", Kind: "date"},
		{ID: "window", Key: "window", Name: "日期范围", Kind: "date_range"},
		{ID: "progress", Key: "progress", Name: "进度", Kind: "percentage"},
		{ID: "source", Key: "source", Name: "链接", Kind: "url"},
		{ID: "reviewer", Key: "reviewer", Name: "审核人", Kind: "member"},
	}
	tags := store.SpaceFieldBinding{FieldID: "tags", DefaultValue: json.RawMessage(`["used", "keep"]`)}
	draft.Types = []store.SpaceType{
		{ID: "work", Key: "work", Name: "工作项", FieldBindings: []store.SpaceFieldBinding{tags,
			{FieldID: "day", DefaultValue: json.RawMessage(`"2024-02-29"`)},
			{FieldID: "window", DefaultValue: json.RawMessage(`{"endDate":"2024-02-29","startDate":"2024-02-28"}`)},
			{FieldID: "progress", DefaultValue: json.RawMessage(`99.999999999999999999`)},
			{FieldID: "source", DefaultValue: json.RawMessage(`"https://example.com/results"`)},
		}},
		{ID: "task", Key: "task", Name: "子任务", IsTask: true, FieldBindings: []store.SpaceFieldBinding{{FieldID: "tags"}, {FieldID: "reviewer"}}},
	}
	save := func() {
		t.Helper()
		draft, err = repo.SaveSpaceDraft(ctx, actor, space.ID, draft)
		must(t, err)
	}
	publish := func() store.SpaceRelease {
		t.Helper()
		save()
		release, err := repo.PublishSpaceDraft(ctx, actor, space.ID, draft.Revision)
		must(t, err)
		return release
	}
	memberValue, err := json.Marshal(actor.MemberID)
	must(t, err)
	draft.Types[1].FieldBindings[1].DefaultValue = memberValue
	save()
	_, err = repo.PublishSpaceDraft(ctx, actor, space.ID, draft.Revision)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_space_field_default")
	draft.Types[1].FieldBindings[1].DefaultValue = nil
	first := publish()
	project, err := repo.CreateProject(ctx, actor, store.CreateProjectInput{Name: "结构化字段项目", SpaceID: space.ID, SpaceReleaseRevision: first.Revision})
	must(t, err)
	item, err := repo.CreateRecord(ctx, actor, project.ID, store.CreateRecordInput{TypeID: "work", Title: "保留历史默认值"}, "")
	must(t, err)
	var actualTags []string
	must(t, json.Unmarshal(item.Values["tags"], &actualTags))
	if !slices.Equal(actualTags, []string{"used", "keep"}) || len(item.Values["window"]) == 0 ||
		string(item.Values["progress"]) != "99.999999999999999999" {
		t.Fatalf("typed defaults lost order, range or precision: %+v", item.Values)
	}
	_, err = repo.CreateRecord(ctx, actor, project.ID, store.CreateRecordInput{TypeID: "work", Title: "显式空数组",
		Values: map[string]json.RawMessage{"tags": json.RawMessage(`[]`)}}, "")
	must(t, err)
	config, err := repo.Config(ctx, actor, project.ID)
	must(t, err)
	config.TaskTemplates = []store.TaskTemplate{{ID: "pack", Name: "类型化任务", ParentTypeID: "work", Items: []store.TaskTemplateItem{
		{ID: "child", TypeID: "task", Title: "执行", Values: map[string]json.RawMessage{"tags": json.RawMessage(`["keep"]`), "reviewer": memberValue}},
	}}}
	_, err = repo.PublishConfig(ctx, actor, project.ID, config)
	requireDomainError(t, err, http.StatusBadRequest, "task_template_member_field_forbidden")
	delete(config.TaskTemplates[0].Items[0].Values, "reviewer")
	config, err = repo.PublishConfig(ctx, actor, project.ID, config)
	must(t, err)
	draft.Types[0].FieldBindings[0].Required = true
	requiresTags := publish()
	_, err = repo.AdoptProjectSpaceRelease(ctx, actor, project.ID, config.Revision, requiresTags.Revision)
	requireDomainError(t, err, http.StatusConflict, "required_field_has_missing_values")
	draft.Types[0].FieldBindings[0].Required = false
	draft.Types[0].FieldBindings[0].DefaultValue = json.RawMessage(`["keep"]`)
	draft.Fields[0].Options = draft.Fields[0].Options[1:]
	noUsedOption := publish()
	_, err = repo.AdoptProjectSpaceRelease(ctx, actor, project.ID, config.Revision, noUsedOption.Revision)
	requireDomainError(t, err, http.StatusConflict, "option_in_use")
	draft.Types[0].FieldBindings = draft.Types[0].FieldBindings[1:]
	withoutBinding := publish()
	config, err = repo.AdoptProjectSpaceRelease(ctx, actor, project.ID, config.Revision, withoutBinding.Revision)
	must(t, err)
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, store.SpaceFieldBinding{FieldID: "tags"})
	reboundWithoutOption := publish()
	_, err = repo.AdoptProjectSpaceRelease(ctx, actor, project.ID, config.Revision, reboundWithoutOption.Revision)
	requireDomainError(t, err, http.StatusConflict, "historical_field_incompatible")
	draft.Fields[0].Options = append(draft.Fields[0].Options, store.Option{ID: "used", Label: "已使用"})
	compatible := publish()
	_, err = repo.AdoptProjectSpaceRelease(ctx, actor, project.ID, config.Revision, compatible.Revision)
	must(t, err)

	legacy, err := repo.CreateProject(ctx, actor, store.CreateProjectInput{Name: "旧版项目的归档字段"})
	must(t, err)
	legacyConfig, err := repo.Config(ctx, actor, legacy.ID)
	must(t, err)
	legacyConfig.Types = []store.Type{{ID: "work", Key: "work", Name: "工作项", Fields: []store.Field{
		{ID: "note", Key: "note", Name: "旧字段", Kind: "text"},
		{ID: "tags", Key: "tags", Name: "新字段", Kind: "multi_select", Options: []store.Option{{ID: "tag", Label: "标签"}}},
	}}}
	legacyConfig, err = repo.PublishConfig(ctx, actor, legacy.ID, legacyConfig)
	must(t, err)
	legacyItem, err := repo.CreateRecord(ctx, actor, legacy.ID, store.CreateRecordInput{TypeID: "work", Title: "稍后恢复"}, "")
	must(t, err)
	legacyItem, err = repo.SetRecordArchived(ctx, actor, legacy.ID, legacyItem.ID, legacyItem.Revision, true)
	must(t, err)
	legacyConfig.Types[0].Fields[0].Required = true
	legacyConfig, err = repo.PublishConfig(ctx, actor, legacy.ID, legacyConfig)
	must(t, err)
	legacyConfig.Types[0].Fields[1].Required = true
	_, err = repo.PublishConfig(ctx, actor, legacy.ID, legacyConfig)
	requireDomainError(t, err, http.StatusConflict, "required_field_has_missing_values")
	_, err = repo.SetRecordArchived(ctx, actor, legacy.ID, legacyItem.ID, legacyItem.Revision, false)
	must(t, err)
}

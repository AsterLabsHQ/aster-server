package store_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func richFieldTestValue(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	must(t, err)
	return raw
}

func assertRichFieldContent(t *testing.T, values map[string]json.RawMessage, markdown string, tags []string) {
	t.Helper()
	var actualMarkdown string
	var actualTags []string
	must(t, json.Unmarshal(values["markdown"], &actualMarkdown))
	must(t, json.Unmarshal(values["labels"], &actualTags))
	if actualMarkdown != markdown || (actualTags == nil) != (tags == nil) || !slices.Equal(actualTags, tags) {
		t.Fatalf("records did not preserve raw Markdown or ordered tags: Markdown=%q, tags=%v", actualMarkdown, actualTags)
	}
}

func exerciseLegacyRichFields(t *testing.T, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "旧版项目 Markdown 与自由标签"})
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.Types = []store.Type{{ID: "entry", Key: "entry", Name: "记录", Fields: []store.Field{
		{ID: "markdown", Key: "markdown", Name: "原文", Kind: "rich_text", Required: true},
		{ID: "labels", Key: "labels", Name: "自由标签", Kind: "tags"},
	}}}
	config.Types[0].Fields[1].Options = []store.Option{{ID: "choice", Label: "不可配置为选项"}}
	_, err = publishRuntimeTypeFixture(ctx, repo, admin, project.ID, config)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_field_option")
	config.Types[0].Fields[1].Options = nil
	config, err = publishRuntimeTypeFixture(ctx, repo, admin, project.ID, config)
	must(t, err)
	form, err := readWorkItemCreateRecordForm(repo, ctx, admin, project.ID, "entry")
	must(t, err)
	if len(form.Fields) != 2 || form.Fields[0].Kind != "rich_text" || !form.Fields[0].Required || form.Fields[1].Kind != "tags" || len(form.Fields[1].Options) != 0 {
		t.Fatalf("legacy create form lacks typed field definitions: %+v", form.Fields)
	}
	boundaryTags := make([]string, 50)
	boundaryTags[0] = strings.Repeat("测", 64)
	for i := 1; i < len(boundaryTags); i++ {
		boundaryTags[i] = fmt.Sprintf("多语言%d🎬", i)
	}
	markdown := "  # 镜头\r\n\t**原文** <em>不转码</em>  \n"
	boundaryMarkdown := strings.Repeat("测", 10922) + "\r\n"
	makeInput := func(md string, tags []string) store.CreateRecordInput {
		t.Helper()
		return store.CreateRecordInput{TypeID: "entry", Title: "富文本记录", Values: map[string]json.RawMessage{
			"markdown": richFieldTestValue(t, md), "labels": richFieldTestValue(t, tags),
		}}
	}
	boundary, err := createRecordForTest(repo, ctx, admin, project.ID, makeInput(boundaryMarkdown, boundaryTags), "")
	must(t, err)
	assertRichFieldContent(t, boundary.Values, boundaryMarkdown, boundaryTags)
	for _, invalid := range []struct {
		name  string
		input store.CreateRecordInput
		code  string
	}{
		{"Markdown over byte limit", makeInput(boundaryMarkdown+"a", []string{}), "invalid_field_value"},
		{"Markdown control", makeInput("a\u0085b", []string{}), "invalid_field_value"},
		{"Markdown only whitespace", makeInput("\r\n\t　", []string{}), "required_field"},
		{"tag over Unicode length", makeInput(markdown, []string{strings.Repeat("测", 65)}), "invalid_field_value"},
		{"tag count over limit", makeInput(markdown, append(slices.Clone(boundaryTags), "额外第 51 个")), "invalid_field_value"},
		{"tag padded", makeInput(markdown, []string{"　标签"}), "invalid_field_value"},
		{"tag exact duplicate", makeInput(markdown, []string{"重复", "重复"}), "invalid_field_value"},
		{"tag control", makeInput(markdown, []string{"标\t签"}), "invalid_field_value"},
	} {
		t.Run(invalid.name, func(t *testing.T) {
			_, err := createRecordForTest(repo, ctx, admin, project.ID, invalid.input, "")
			requireDomainError(t, err, http.StatusBadRequest, invalid.code)
		})
	}

	labels := []string{"镜头 / 场景🎬", "Review", "review", "café"}
	const key = "rich-fields-original"
	input := makeInput(markdown, labels)
	item, err := createRecordForTest(repo, ctx, admin, project.ID, input, key)
	must(t, err)
	assertRichFieldContent(t, item.Values, markdown, labels)
	newMarkdown, newLabels := markdown+"\n> 修改", []string{"café", "镜头 / 场景🎬"}
	updated, err := updateRecordForTest(repo, ctx, admin, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision, Values: makeInput(newMarkdown, newLabels).Values})
	must(t, err)
	refetched, err := readWorkItemRecord(repo, ctx, admin, project.ID, item.ID)
	must(t, err)
	if refetched.Revision != updated.Revision {
		t.Fatalf("refetch did not see updated revision: got %d, want %d", refetched.Revision, updated.Revision)
	}
	assertRichFieldContent(t, refetched.Values, newMarkdown, newLabels)
	replayed, err := createRecordForTest(repo, ctx, admin, project.ID, input, key)
	must(t, err)
	if replayed.ID != item.ID || replayed.Revision != item.Revision {
		t.Fatalf("idempotent replay did not recover original rich field record: %+v", replayed)
	}
	assertRichFieldContent(t, replayed.Values, markdown, labels)
	_, err = createRecordForTest(repo, ctx, admin, project.ID, makeInput(markdown, []string{"review", "Review", "镜头 / 场景🎬", "café"}), key)
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")

	_, err = updateRecordForTest(repo, ctx, admin, project.ID, item.ID, store.UpdateRecordInput{Revision: updated.Revision,
		Values: map[string]json.RawMessage{"labels": json.RawMessage(`[]`)}})
	must(t, err)
	config.Types[0].Fields[1].Required = true
	_, err = publishRuntimeTypeFixture(ctx, repo, admin, project.ID, config)
	requireDomainError(t, err, http.StatusConflict, "required_field_has_missing_values")
}

func exerciseAdoptedRichFields(t *testing.T, db *sql.DB, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	writer := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	reader := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	const markdown = "  # 草稿\r\n\tLiteral _% / **编辑器**\n"
	labels := []string{"Case", "镜头 / 场景🎬"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "空间 Markdown 与自由标签")
	must(t, err)
	draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	draft.Fields = []store.ProjectField{
		{ID: "markdown", Key: "markdown", Name: "原文", Kind: "rich_text"},
		{ID: "labels", Key: "labels", Name: "自由标签", Kind: "tags"},
		{ID: "optional-note", Key: "optional-note", Name: "补充说明", Kind: "rich_text"},
		{ID: "optional-tags", Key: "optional-tags", Name: "补充标签", Kind: "tags"},
	}
	draft.Roles = []store.ProjectRoleDefinition{{ID: "lead", Key: "lead", Name: "审核"}}
	draft.Types = []store.ProjectWorkItemType{{ID: "entry", Key: "entry", Name: "记录", RoleIDs: []string{"lead"},
		CreateFormID: "entry-create", DetailFormID: "entry-detail", FieldBindings: []store.ProjectFieldBinding{
			{FieldID: "markdown", Required: true, DefaultValue: richFieldTestValue(t, markdown)},
			{FieldID: "labels", Required: true, DefaultValue: richFieldTestValue(t, labels)},
			{FieldID: "optional-note"},
			{FieldID: "optional-tags"},
		}}}
	formFields := []store.ProjectFormField{{FieldID: "markdown"}, {FieldID: "labels"}, {FieldID: "optional-note"}, {FieldID: "optional-tags"}}
	draft.Forms = []store.ProjectForm{
		{ID: "entry-create", Key: "entry-create", Name: "创建记录", TypeID: "entry", Context: "create", Fields: slices.Clone(formFields)},
		{ID: "entry-detail", Key: "entry-detail", Name: "查看记录", TypeID: "entry", Context: "detail", Fields: slices.Clone(formFields)},
	}
	defaultLabels := draft.Types[0].FieldBindings[1].DefaultValue
	draft.Types[0].FieldBindings[1].DefaultValue = json.RawMessage(`[]`)
	draft, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
	must(t, err)
	_, err = publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_field_default")
	draft.Types[0].FieldBindings[1].DefaultValue = defaultLabels
	publish := func() definitionVersion {
		t.Helper()
		saved, err := saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
		must(t, err)
		draft = saved
		release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
		must(t, err)
		return release
	}
	release := publish()
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "使用空间字段的项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, actor := range []store.Principal{writer, reader} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	createForm, err := readWorkItemCreateRecordForm(repo, ctx, writer, project.ID, "entry")
	must(t, err)
	if createForm.ID != "entry-create" || len(createForm.Fields) != 4 || !createForm.Fields[0].Required || !createForm.Fields[1].Required ||
		createForm.Fields[0].Kind != "rich_text" || createForm.Fields[1].Kind != "tags" {
		t.Fatalf("create form lost required typed defaults: %+v", createForm)
	}
	formDefaults := map[string]json.RawMessage{"markdown": createForm.Fields[0].DefaultValue, "labels": createForm.Fields[1].DefaultValue}
	assertRichFieldContent(t, formDefaults, markdown, labels)
	_, err = createRecordForTest(repo, ctx, writer, project.ID, store.CreateRecordInput{TypeID: "entry", Title: "显式空标签",
		Values: map[string]json.RawMessage{"labels": json.RawMessage(`[]`)},
	}, "")
	requireDomainError(t, err, http.StatusBadRequest, "required_field")
	_, err = createRecordForTest(repo, ctx, writer, project.ID, store.CreateRecordInput{TypeID: "entry", Title: "显式空 Markdown",
		Values: map[string]json.RawMessage{"markdown": json.RawMessage(`""`)},
	}, "")
	requireDomainError(t, err, http.StatusBadRequest, "required_field")

	const originalNote, writerKey = "**内部未发布内容**\n", "rich-acl-replay"
	originalLabels := []string{"初版内部🌱", "中文标签"}
	input := store.CreateRecordInput{TypeID: "entry", Title: "一份文档", Values: map[string]json.RawMessage{
		"optional-note": richFieldTestValue(t, originalNote), "optional-tags": richFieldTestValue(t, originalLabels),
	}}
	item, err := createRecordForTest(repo, ctx, writer, project.ID, input, writerKey)
	must(t, err)
	assertRichFieldContent(t, item.Values, markdown, labels)
	empty, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "entry", Title: "第二份文档", Values: map[string]json.RawMessage{
		"markdown": richFieldTestValue(t, "  # Other source\n"), "labels": richFieldTestValue(t, []string{"其他"}),
		"optional-note": json.RawMessage(`""`), "optional-tags": json.RawMessage(`[]`),
	}}, "")
	must(t, err)
	search := func(actor store.Principal, filter *store.RecordQueryFilter, viewID string, want ...string) {
		t.Helper()
		page, err := queryRecords(repo, ctx, actor, project.ID, store.RecordQueryInput{TypeIDs: []string{"entry"}, Filter: filter, ViewID: viewID})
		must(t, err)
		ids := make([]string, 0, len(page.Items))
		for _, record := range page.Items {
			ids = append(ids, record.ID)
		}
		if !slices.Equal(ids, want) {
			t.Fatalf("query filter %+v, view %q returned %v, wanted %v", filter, viewID, ids, want)
		}
	}
	for _, check := range []struct {
		field, op string
		value     any
		want      string
	}{
		{"markdown", "eq", markdown, item.ID},
		{"markdown", "ne", markdown, empty.ID},
		{"markdown", "contains", "literal _%", item.ID},
		{"labels", "eq", labels, item.ID},
		{"labels", "eq", []string{labels[1], labels[0]}, ""},
		{"labels", "contains", labels[1], item.ID},
		{"labels", "contains", "case", ""},
		{"optional-note", "is_empty", nil, empty.ID},
		{"optional-tags", "is_empty", nil, empty.ID},
		{"optional-tags", "is_set", nil, item.ID},
	} {
		filter := store.RecordQueryFilter{FieldID: check.field, Operator: check.op}
		if check.value != nil {
			filter.Value = richFieldTestValue(t, check.value)
		}
		if check.want == "" {
			search(reader, &filter, "")
			continue
		}
		search(reader, &filter, "", check.want)
	}
	for _, raw := range []json.RawMessage{richFieldTestValue(t, " 标签"), json.RawMessage(`"\ud800"`), {'"', 0xFF, '"'}} {
		invalidFilter := store.RecordQueryFilter{FieldID: "labels", Operator: "contains", Value: raw}
		_, err = queryRecords(repo, ctx, writer, project.ID, store.RecordQueryInput{TypeIDs: []string{"entry"}, Filter: &invalidFilter})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_record_filter")
	}
	view := func(needle string) string {
		t.Helper()
		saved, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{Name: "查找 " + needle, Search: needle, TypeID: "entry", Mode: "list", Visibility: "shared"})
		must(t, err)
		return saved.ID
	}
	search(reader, nil, view("场景🎬"), item.ID)
	search(reader, nil, view("Case, 镜头"))
	_, err = db.ExecContext(ctx, `UPDATE records SET attributes=jsonb_set(attributes,'{optional-tags}', '{"脏数据": true}'::jsonb)
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, empty.ID)
	must(t, err)
	search(reader, nil, view("脏数据"))
	search(reader, &store.RecordQueryFilter{FieldID: "optional-tags", Operator: "contains", Value: richFieldTestValue(t, "脏数据")}, "")
	_, err = db.ExecContext(ctx, `UPDATE records SET attributes=jsonb_set(attributes,'{optional-tags}', '[]'::jsonb)
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, empty.ID)
	must(t, err)

	const editedNote = "\t# 内部进度\r\n"
	editedLabels := []string{"中文标签", "内部复核"}
	updated, err := updateRecordForTest(repo, ctx, admin, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision,
		Values:          map[string]json.RawMessage{"optional-note": richFieldTestValue(t, editedNote), "optional-tags": richFieldTestValue(t, editedLabels)},
		RoleAssignments: map[string][]string{"lead": {reader.MemberID}},
	})
	must(t, err)
	for i := 2; i < len(draft.Types[0].FieldBindings); i++ {
		draft.Types[0].FieldBindings[i].ReadRoleIDs = []string{"lead"}
		draft.Types[0].FieldBindings[i].WriteRoleIDs = []string{"lead"}
	}
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	protected := publish()
	config, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, protected.Revision)
	must(t, err)
	for _, check := range []struct {
		actor    store.Principal
		canRead  bool
		wantSize int
	}{{admin, true, 4}, {reader, true, 4}, {writer, false, 2}} {
		form, err := readWorkItemRecordDetailForm(repo, ctx, check.actor, project.ID, item.ID)
		must(t, err)
		current, err := readWorkItemRecord(repo, ctx, check.actor, project.ID, item.ID)
		must(t, err)
		if form.ID != "entry-detail" || !form.RecordRevision.Valid() || form.RecordRevision != current.WorkItemRevision || len(form.Fields) != check.wantSize {
			t.Fatalf("detail form ACL for %s did not project fields correctly: %+v", check.actor.MemberID, form)
		}
		history, err := readWorkItemRecordHistory(repo, ctx, check.actor, project.ID, item.ID, store.RecordPageQuery{})
		must(t, err)
		before := map[string]json.RawMessage{}
		after := map[string]json.RawMessage{}
		for _, event := range history.Items {
			if event.Type == "work_item.updated" {
				for _, change := range event.Changes {
					before[change.FieldID], after[change.FieldID] = change.Before, change.After
				}
			}
		}
		if check.canRead {
			assertRichFieldContent(t, map[string]json.RawMessage{"markdown": before["optional-note"], "labels": before["optional-tags"]}, originalNote, originalLabels)
			assertRichFieldContent(t, map[string]json.RawMessage{"markdown": after["optional-note"], "labels": after["optional-tags"]}, editedNote, editedLabels)
		} else if after["optional-note"] != nil || after["optional-tags"] != nil {
			t.Fatalf("historical Markdown/tag values leaked after role restriction: %+v", after)
		}
	}
	protectedFilter := store.RecordQueryFilter{FieldID: "optional-tags", Operator: "contains", Value: richFieldTestValue(t, "内部复核")}
	search(writer, &protectedFilter, "")
	search(reader, &protectedFilter, "", item.ID)
	search(writer, &store.RecordQueryFilter{FieldID: "optional-note", Operator: "is_empty"}, "")
	replayed, err := createRecordForTest(repo, ctx, writer, project.ID, input, writerKey)
	must(t, err)
	if replayed.ID != item.ID || replayed.Values["optional-note"] != nil || replayed.Values["optional-tags"] != nil {
		t.Fatalf("create retry changed response identity or leaked historical hidden values: %+v", replayed)
	}
	assertRichFieldContent(t, replayed.Values, markdown, labels)
	_, err = updateRecordForTest(repo, ctx, writer, project.ID, item.ID, store.UpdateRecordInput{Revision: updated.Revision,
		Values: map[string]json.RawMessage{"optional-note": richFieldTestValue(t, "越权修改")},
	})
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")

	// Retire then rebind the same field ID as text. Valid raw string shape cannot erase its original kind.
	bindings := slices.Clone(draft.Types[0].FieldBindings)
	forms := make([][]store.ProjectFormField, len(draft.Forms))
	for i := range draft.Forms {
		forms[i] = slices.Clone(draft.Forms[i].Fields)
		draft.Forms[i].Fields = slices.DeleteFunc(draft.Forms[i].Fields, func(field store.ProjectFormField) bool { return field.FieldID == "markdown" })
	}
	draft.Types[0].FieldBindings = slices.DeleteFunc(draft.Types[0].FieldBindings, func(binding store.ProjectFieldBinding) bool { return binding.FieldID == "markdown" })
	unbound := publish()
	config, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, unbound.Revision)
	must(t, err)
	draft.Types[0].FieldBindings = bindings
	for i := range draft.Forms {
		draft.Forms[i].Fields = forms[i]
	}
	for i := range draft.Fields {
		if draft.Fields[i].ID == "markdown" {
			draft.Fields[i].Kind = "text"
		}
	}
	incompatible := publish()
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, incompatible.Revision)
	requireDomainError(t, err, http.StatusConflict, "historical_field_incompatible")
}

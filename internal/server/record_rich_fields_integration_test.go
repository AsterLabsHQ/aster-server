package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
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

func TestProjectRichTextAndTagsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := createAPITestProjectInOwnSpace(t, repo, admin, configmodel.CreateProjectInput{Name: "旧版项目 Markdown 与自由标签"})
	must(t, err)
	definition := configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{{ID: "entry", Key: "entry", Name: "记录", FieldBindings: []configmodel.ProjectFieldBinding{
			{FieldID: "markdown", Required: true}, {FieldID: "labels"},
		}}},
		Fields: []configmodel.ProjectField{
			{ID: "markdown", Key: "markdown", Name: "原文", Kind: "rich_text"},
			{ID: "labels", Key: "labels", Name: "自由标签", Kind: "tags"},
		},
	}
	definition.Fields[1].Options = []configmodel.Option{{ID: "choice", Label: "不可配置为选项"}}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_field_option")
	definition.Fields[1].Options = nil
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	form, err := repo.WorkItems.CreateRecordForm(ctx, workItemActorForAPITest(t, admin), project.ID, "entry")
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
	makeInput := func(md string, tags []string) workitemmodel.CreateWorkItemInput {
		t.Helper()
		return workitemmodel.CreateWorkItemInput{TypeID: "entry", Title: "富文本记录", Values: map[string]json.RawMessage{
			"markdown": richFieldTestValue(t, md), "labels": richFieldTestValue(t, tags),
		}}
	}
	boundary, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, makeInput(boundaryMarkdown, boundaryTags), "")
	must(t, err)
	assertRichFieldContent(t, boundary.Values, boundaryMarkdown, boundaryTags)
	for _, invalid := range []struct {
		name  string
		input workitemmodel.CreateWorkItemInput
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
			_, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, invalid.input, "")
			requireDomainError(t, err, http.StatusBadRequest, invalid.code)
		})
	}

	// The samples cover the documented syntax, the object links and source that
	// an editor may not know. All of it comes back as it was sent.
	for name, sample := range map[string]string{
		"blocks":       "# 一级\n\n标题\n===\n\n> 引用\n> > 嵌套\n\n***\n\n    缩进代码\n",
		"lists":        "1. 一\n   - 二\n     * 三\n\n- [ ] 待办\n- [x] 完成\n",
		"table":        "| 左 | 中 |\n|:--|:-:|\n| a \\| b | `x | y` |\n",
		"code":         "~~~go title=\"main.go\"\nfmt.Println(\"<b>\")\t// 注释\n~~~\n`` ` ``\n",
		"inline":       "**粗** _斜_ ~~删~~ 换行  \n\\*转义\\* &amp; &#x4E2D; <https://example.test/?a=1&b=2>\n",
		"references":   "[文档][1] ![图][图]\n\n[1]: https://example.test \"标题\"\n[图]: aster:file/0190a5b0-7e1c-7c55-8b43-0f6a3c1d2e4f\n",
		"object links": "[周](aster:member/zhou) [登录失败](aster:work-item/" + project.ID + "/" + boundary.ID + ") ![截图](aster:file/0190a5b0-7e1c-7c55-8b43-0f6a3c1d2e4f)",
		"html":         "<details open>\n<summary>更多</summary>\n\n<script>alert(1)</script>\n</details>\n<!-- 注释 -->\n",
		"unknown":      "脚注[^1] ==高亮== $x^2$ :smile: {{宏|参数}} \n\n:::warning\n自定义块\n:::\n\n[^1]: 说明\n",
		"characters":   "\ufeff👩‍👩‍👧 e\u0301 \u200b\u202e左 \u2028行\r混合\r\n尾部 \t\n\n",
	} {
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, makeInput(markdown, nil), "")
		must(t, err)
		record, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision,
			Values: map[string]json.RawMessage{"markdown": richFieldTestValue(t, sample)}})
		must(t, err)
		record, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID)
		must(t, err)
		comment, err := repo.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, workitemmodel.CreateRecordCommentInput{Body: sample}, "")
		must(t, err)
		var stored string
		must(t, json.Unmarshal(record.Values["markdown"], &stored))
		if stored != sample || comment.Body != strings.TrimSpace(sample) {
			t.Errorf("%s: the field holds %q and the comment %q, want %q", name, stored, comment.Body, sample)
		}
	}

	labels := []string{"镜头 / 场景🎬", "Review", "review", "café"}
	const key = "rich-fields-original"
	input := makeInput(markdown, labels)
	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, input, key)
	must(t, err)
	assertRichFieldContent(t, item.Values, markdown, labels)
	newMarkdown, newLabels := markdown+"\n> 修改", []string{"café", "镜头 / 场景🎬"}
	updated, err := repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision, Values: makeInput(newMarkdown, newLabels).Values})
	must(t, err)
	refetched, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID)
	must(t, err)
	if refetched.Revision != updated.Revision {
		t.Fatalf("refetch did not see updated revision: got %d, want %d", refetched.Revision, updated.Revision)
	}
	assertRichFieldContent(t, refetched.Values, newMarkdown, newLabels)
	replayed, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, input, key)
	must(t, err)
	if replayed.ID != item.ID || replayed.Revision != item.Revision {
		t.Fatalf("idempotent replay did not recover original rich field record: %+v", replayed)
	}
	assertRichFieldContent(t, replayed.Values, markdown, labels)
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, makeInput(markdown, []string{"review", "Review", "镜头 / 场景🎬", "café"}), key)
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")

	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: updated.Revision,
		Values: map[string]json.RawMessage{"labels": json.RawMessage(`[]`)}})
	must(t, err)
	definition.Types[0].FieldBindings[1].Required = true
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	requireDomainError(t, err, http.StatusConflict, "required_field_has_missing_values")
}

func TestAdoptedRichTextAndTagsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	writer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	const markdown = "  # 草稿\r\n\tLiteral _% / **编辑器**\n"
	labels := []string{"Case", "镜头 / 场景🎬"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "空间 Markdown 与自由标签")
	must(t, err)
	draft := configmodel.ProjectDefinition{}
	draft.Fields = []configmodel.ProjectField{
		{ID: "markdown", Key: "markdown", Name: "原文", Kind: "rich_text"},
		{ID: "labels", Key: "labels", Name: "自由标签", Kind: "tags"},
		{ID: "optional-note", Key: "optional-note", Name: "补充说明", Kind: "rich_text"},
		{ID: "optional-tags", Key: "optional-tags", Name: "补充标签", Kind: "tags"},
	}
	draft.Roles = []configmodel.ProjectRoleDefinition{{ID: "lead", Key: "lead", Name: "审核"}}
	draft.Types = []configmodel.ProjectWorkItemType{{ID: "entry", Key: "entry", Name: "记录", RoleIDs: []string{"lead"},
		CreateFormID: "entry-create", DetailFormID: "entry-detail", FieldBindings: []configmodel.ProjectFieldBinding{
			{FieldID: "markdown", Required: true, DefaultValue: richFieldTestValue(t, markdown)},
			{FieldID: "labels", Required: true, DefaultValue: richFieldTestValue(t, labels)},
			{FieldID: "optional-note"},
			{FieldID: "optional-tags"},
		}}}
	formFields := []configmodel.ProjectFormField{{FieldID: "markdown"}, {FieldID: "labels"}, {FieldID: "optional-note"}, {FieldID: "optional-tags"}}
	draft.Forms = []configmodel.ProjectForm{
		{ID: "entry-create", Key: "entry-create", Name: "创建记录", TypeID: "entry", Context: "create", Fields: slices.Clone(formFields)},
		{ID: "entry-detail", Key: "entry-detail", Name: "查看记录", TypeID: "entry", Context: "detail", Fields: slices.Clone(formFields)},
	}
	defaultLabels := draft.Types[0].FieldBindings[1].DefaultValue
	draft.Types[0].FieldBindings[1].DefaultValue = json.RawMessage(`[]`)
	_, err = projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForAPITest(t, admin), space.ID, draft)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_field_default")
	draft.Types[0].FieldBindings[1].DefaultValue = defaultLabels
	publish := func() configmodel.Template {
		t.Helper()
		return publishAPITestTemplate(t, repo, admin, space.ID, draft)
	}
	release := publish()
	project, err := createAPITestProjectFromTemplate(t, ctx, repo, admin, configmodel.CreateProjectInput{Name: "使用空间字段的项目", SpaceID: space.ID}, release)
	must(t, err)
	for _, actor := range []testworld.Actor{writer, reader} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	createForm, err := repo.WorkItems.CreateRecordForm(ctx, workItemActorForAPITest(t, writer), project.ID, "entry")
	must(t, err)
	if createForm.ID != "entry-create" || len(createForm.Fields) != 4 || !createForm.Fields[0].Required || !createForm.Fields[1].Required ||
		createForm.Fields[0].Kind != "rich_text" || createForm.Fields[1].Kind != "tags" {
		t.Fatalf("create form lost required typed defaults: %+v", createForm)
	}
	formDefaults := map[string]json.RawMessage{"markdown": createForm.Fields[0].DefaultValue, "labels": createForm.Fields[1].DefaultValue}
	assertRichFieldContent(t, formDefaults, markdown, labels)
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, writer), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "entry", Title: "显式空标签",
		Values: map[string]json.RawMessage{"labels": json.RawMessage(`[]`)},
	}, "")
	requireFieldError(t, err, "required_field", "labels")
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, writer), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "entry", Title: "显式空 Markdown",
		Values: map[string]json.RawMessage{"markdown": json.RawMessage(`""`)},
	}, "")
	requireDomainError(t, err, http.StatusBadRequest, "required_field")

	const originalNote, writerKey = "**内部未发布内容**\n", "rich-acl-replay"
	originalLabels := []string{"初版内部🌱", "中文标签"}
	input := workitemmodel.CreateWorkItemInput{TypeID: "entry", Title: "一份文档", Values: map[string]json.RawMessage{
		"optional-note": richFieldTestValue(t, originalNote), "optional-tags": richFieldTestValue(t, originalLabels),
	}}
	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, writer), project.ID, input, writerKey)
	must(t, err)
	assertRichFieldContent(t, item.Values, markdown, labels)
	empty, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "entry", Title: "第二份文档", Values: map[string]json.RawMessage{
		"markdown": richFieldTestValue(t, "  # Other source\n"), "labels": richFieldTestValue(t, []string{"其他"}),
		"optional-note": json.RawMessage(`""`), "optional-tags": json.RawMessage(`[]`),
	}}, "")
	must(t, err)
	search := func(actor testworld.Actor, filter *viewsmodel.RecordQueryFilter, viewID string, want ...string) {
		t.Helper()
		page, err := repo.WorkItemQuery.QueryRecords(ctx, fieldQueryCaller(t, actor), project.ID, workitemquery.RecordQueryInput{TypeIDs: []string{"entry"}, Filter: filter, ViewID: viewID})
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
		filter := viewsmodel.RecordQueryFilter{FieldID: check.field, Operator: check.op}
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
		invalidFilter := viewsmodel.RecordQueryFilter{FieldID: "labels", Operator: "contains", Value: raw}
		_, err = repo.WorkItemQuery.QueryRecords(ctx, fieldQueryCaller(t, writer), project.ID, workitemquery.RecordQueryInput{TypeIDs: []string{"entry"}, Filter: &invalidFilter})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_record_filter")
	}
	view := func(needle string) string {
		t.Helper()
		saved, err := repo.Views.CreateView(ctx, viewsActorForAPITest(t, admin), project.ID, viewsmodel.ViewInput{Name: "查找 " + needle, Search: needle, TypeID: "entry", Mode: "list", Visibility: "shared"})
		must(t, err)
		return saved.ID
	}
	search(reader, nil, view("场景🎬"), item.ID)
	search(reader, nil, view("Case, 镜头"))
	_, err = db.ExecContext(ctx, `UPDATE records SET attributes=jsonb_set(attributes,'{optional-tags}', '{"脏数据": true}'::jsonb)
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, empty.ID)
	must(t, err)
	search(reader, nil, view("脏数据"))
	search(reader, &viewsmodel.RecordQueryFilter{FieldID: "optional-tags", Operator: "contains", Value: richFieldTestValue(t, "脏数据")}, "")
	_, err = db.ExecContext(ctx, `UPDATE records SET attributes=jsonb_set(attributes,'{optional-tags}', '[]'::jsonb)
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, empty.ID)
	must(t, err)

	const editedNote = "\t# 内部进度\r\n"
	editedLabels := []string{"中文标签", "内部复核"}
	updated, err := repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
		Values:          map[string]json.RawMessage{"optional-note": richFieldTestValue(t, editedNote), "optional-tags": richFieldTestValue(t, editedLabels)},
		RoleAssignments: map[string][]string{"lead": {reader.MemberID}},
	})
	must(t, err)
	for i := 2; i < len(draft.Types[0].FieldBindings); i++ {
		draft.Types[0].FieldBindings[i].ReadRoleIDs = []string{"lead"}
		draft.Types[0].FieldBindings[i].WriteRoleIDs = []string{"lead"}
	}
	config, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	protected := publish()
	config, err = adoptFieldTemplate(t, ctx, repo, admin, project.ID, config.Revision, protected)
	must(t, err)
	for _, check := range []struct {
		actor    testworld.Actor
		canRead  bool
		wantSize int
	}{{admin, true, 4}, {reader, true, 4}, {writer, false, 2}} {
		form, err := repo.WorkItems.RecordDetailForm(ctx, workItemActorForAPITest(t, check.actor), project.ID, item.ID)
		must(t, err)
		current, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, check.actor), project.ID, item.ID)
		must(t, err)
		if form.ID != "entry-detail" || !form.RecordRevision.Valid() || form.RecordRevision != current.WorkItemRevision || len(form.Fields) != check.wantSize {
			t.Fatalf("detail form ACL for %s did not project fields correctly: %+v", check.actor.MemberID, form)
		}
		history, err := repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, check.actor), project.ID, item.ID, workitemmodel.RecordPageQuery{})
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
	protectedFilter := viewsmodel.RecordQueryFilter{FieldID: "optional-tags", Operator: "contains", Value: richFieldTestValue(t, "内部复核")}
	search(writer, &protectedFilter, "")
	search(reader, &protectedFilter, "", item.ID)
	search(writer, &viewsmodel.RecordQueryFilter{FieldID: "optional-note", Operator: "is_empty"}, "")
	replayed, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, writer), project.ID, input, writerKey)
	must(t, err)
	if replayed.ID != item.ID || replayed.Values["optional-note"] != nil || replayed.Values["optional-tags"] != nil {
		t.Fatalf("create retry changed response identity or leaked historical hidden values: %+v", replayed)
	}
	assertRichFieldContent(t, replayed.Values, markdown, labels)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, writer), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: updated.Revision,
		Values: map[string]json.RawMessage{"optional-note": richFieldTestValue(t, "越权修改")},
	})
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")

	// Retire then rebind the same field ID as text. Valid raw string shape cannot erase its original kind.
	bindings := slices.Clone(draft.Types[0].FieldBindings)
	forms := make([][]configmodel.ProjectFormField, len(draft.Forms))
	for i := range draft.Forms {
		forms[i] = slices.Clone(draft.Forms[i].Fields)
		draft.Forms[i].Fields = slices.DeleteFunc(draft.Forms[i].Fields, func(field configmodel.ProjectFormField) bool { return field.FieldID == "markdown" })
	}
	draft.Types[0].FieldBindings = slices.DeleteFunc(draft.Types[0].FieldBindings, func(binding configmodel.ProjectFieldBinding) bool { return binding.FieldID == "markdown" })
	unbound := publish()
	config, err = adoptFieldTemplate(t, ctx, repo, admin, project.ID, config.Revision, unbound)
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
	_, err = adoptFieldTemplate(t, ctx, repo, admin, project.ID, config.Revision, incompatible)
	requireDomainError(t, err, http.StatusConflict, "historical_field_incompatible")
}

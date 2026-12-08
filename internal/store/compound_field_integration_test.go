package store_test

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestCompoundFieldCompatibilityOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	outsider := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "供应商报价复合字段")
	must(t, err)
	draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	phase := store.CompoundFieldChild{ID: "phase", Name: "阶段", Kind: "select", Options: []store.Option{{ID: "open", Label: "可选"}, {ID: "hold", Label: "保留"}}}
	initialChildren := []store.CompoundFieldChild{
		{ID: "vendor", Name: "供应方", Kind: "text", Required: true},
		{ID: "quote", Name: "报价", Kind: "number"},
		{ID: "tax", Name: "税费", Kind: "number"},
		phase,
	}
	draft.Fields = []store.ProjectField{{ID: "bids", Key: "bids", Name: "报价明细", Kind: "compound", Children: initialChildren}}
	draft.Roles = []store.ProjectRoleDefinition{{ID: "lead", Key: "lead", Name: "审核人"}}
	draft.Types = []store.ProjectWorkItemType{{ID: "purchase", Key: "purchase", Name: "采购事项", RoleIDs: []string{"lead"},
		WorkflowIDs: []string{"buy"}, DefaultWorkflowID: "buy", FieldBindings: []store.ProjectFieldBinding{
			{FieldID: "bids", ReadRoleIDs: []string{"lead"}, WriteRoleIDs: []string{"lead"}},
		},
	}}
	draft.Workflows = []store.ProjectWorkflow{{ID: "buy", Key: "buy", Name: "采购审批", InitialStatusID: "todo",
		Statuses:    []store.WorkflowStatus{{ID: "todo", Name: "待审批", Category: "todo"}, {ID: "done", Name: "已通过", Category: "done"}},
		Transitions: []store.ProjectWorkflowTransition{{From: "todo", To: "done", RoleIDs: []string{"lead"}, FormID: "review"}},
	}}
	draft.Forms = []store.ProjectForm{{ID: "review", Key: "review", Name: "审核报价", TypeID: "purchase", Context: "transition",
		Fields: []store.ProjectFormField{{FieldID: "bids", Required: true}},
	}}
	publish := func(children []store.CompoundFieldChild) definitionVersion {
		t.Helper()
		draft.Fields[0].Children = children
		saved, err := saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
		must(t, err)
		draft = saved
		release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
		must(t, err)
		return release
	}
	initial := publish(initialChildren)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "实际报价运行项目", SpaceID: space.ID}, initial.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, outsider.MemberID, "editor")
	must(t, err)
	getConfig := func() store.ProjectConfig {
		t.Helper()
		config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
		must(t, err)
		return config
	}
	fieldValue := func(raw string) map[string]json.RawMessage {
		return map[string]json.RawMessage{"bids": json.RawMessage(raw)}
	}
	create := func(title, raw string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "purchase", Title: title,
			RoleAssignments: map[string][]string{"lead": {admin.MemberID}}, Values: fieldValue(raw)}, "")
		must(t, err)
		return item
	}
	const original = `[{"vendor":"内部供应商","quote":9007199254740993.33,"tax":41.125,"phase":"open"},{"vendor":"第二供应商","quote":12.5}]`
	item := create("带有两行报价", original)
	implicit := create("等待旧版审批", `[{"vendor":"第三供应方","tax":3.3}]`)
	newChoiceImplicit := create("使用新选项的旧版审批", `[{"vendor":"第四供应方","phase":"open"}]`)
	newChoiceExplicit := create("使用新选项并补充旧版审批", `[{"vendor":"第五供应方","phase":"open"}]`)
	archived := create("保存历史选项", `[{"vendor":"已归档供应商","phase":"hold"}]`)
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	empty := create("报价未填", `[]`)

	read, err := readWorkItemRecord(repo, ctx, outsider, project.ID, item.ID)
	must(t, err)
	if read.Values["bids"] != nil || len(read.FlowTransitions) != 1 || len(read.FlowTransitions[0].Form.Fields) != 0 {
		t.Fatalf("compound field appeared in unauthorized detail or pinned form: %+v", read)
	}
	_, err = updateRecordForTest(repo, ctx, outsider, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision,
		Values: fieldValue(`[{"vendor":"未经授权修改"}]`)})
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	for _, check := range []struct {
		op    string
		actor store.Principal
		ids   []string
	}{
		{"is_set", admin, []string{item.ID, implicit.ID, newChoiceImplicit.ID, newChoiceExplicit.ID}}, {"is_empty", admin, []string{empty.ID}},
		{"is_set", outsider, nil}, {"is_empty", outsider, nil},
	} {
		result, err := queryRecords(repo, ctx, check.actor, project.ID, store.RecordQueryInput{TypeIDs: []string{"purchase"},
			Filter: &store.RecordQueryFilter{Operator: check.op, FieldID: "bids"}})
		must(t, err)
		var ids []string
		for _, row := range result.Items {
			ids = append(ids, row.ID)
		}
		if !slices.Equal(slices.Sorted(slices.Values(ids)), slices.Sorted(slices.Values(check.ids))) {
			t.Fatalf("%s %s matched %v, want %v", check.actor.MemberID, check.op, ids, check.ids)
		}
	}
	for _, actor := range []store.Principal{admin, outsider} {
		result, err := exportRecords(repo, ctx, actor, project.ID, recordExportInput{RecordIDs: []string{item.ID}, Columns: []string{"__title", "bids"}})
		must(t, err)
		rows, err := csv.NewReader(bytes.NewReader(result.CSV)).ReadAll()
		must(t, err)
		if len(rows) != 2 || len(rows[1]) != 2 || rows[1][0] != item.Title {
			t.Fatalf("%s export did not include the expected row: %v", actor.MemberID, rows)
		}
		cell := rows[1][1]
		if actor == admin && (!strings.Contains(cell, "9007199254740993.33") || !strings.Contains(cell, "内部供应商")) || actor == outsider && cell != "" {
			t.Fatalf("%s export gave wrong compound CSV cell %q", actor.MemberID, cell)
		}
	}
	masked, err := exportRecords(repo, ctx, outsider, project.ID, recordExportInput{RecordIDs: []string{item.ID}, Columns: []string{"bids"}})
	must(t, err)
	maskedRows, err := csv.NewReader(bytes.NewReader(masked.CSV)).ReadAll()
	must(t, err)
	if !reflect.DeepEqual(maskedRows, [][]string{{"bids"}, {""}}) {
		t.Fatalf("single masked cell did not preserve the selected row: %v", maskedRows)
	}

	change := func(fn func([]store.CompoundFieldChild) []store.CompoundFieldChild) []store.CompoundFieldChild {
		return fn(slices.Clone(initialChildren))
	}
	before := getConfig()
	for _, check := range []struct {
		name string
		edit func([]store.CompoundFieldChild) []store.CompoundFieldChild
	}{
		{"remove populated child", func(fields []store.CompoundFieldChild) []store.CompoundFieldChild { return slices.Delete(fields, 1, 2) }},
		{"retype a numerically compatible populated child", func(fields []store.CompoundFieldChild) []store.CompoundFieldChild {
			fields[2].Kind = "percentage"
			return fields
		}},
		{"remove an option used only by an archived row", func(fields []store.CompoundFieldChild) []store.CompoundFieldChild {
			fields[3].Options = fields[3].Options[:1]
			return fields
		}},
		{"require a child absent from existing rows", func(fields []store.CompoundFieldChild) []store.CompoundFieldChild {
			return append(fields, store.CompoundFieldChild{ID: "terms", Name: "商务条款", Kind: "text", Required: true})
		}},
	} {
		t.Run(check.name, func(t *testing.T) {
			version := publish(change(check.edit))
			preview, err := previewDefinitionFixturePublication(ctx, repo, admin, project.ID, version.Revision)
			must(t, err)
			if !slices.ContainsFunc(preview.Issues, func(issue store.ConfigurationIssue) bool { return issue.Code == "compound_field_in_use" }) {
				t.Fatalf("compatibility preview accepted a destructive change: %+v", preview)
			}
			_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, before.Revision, version.Revision)
			requireDomainError(t, err, http.StatusConflict, "compound_field_in_use")
			if !reflect.DeepEqual(before, getConfig()) {
				t.Fatal("rejected adoption changed the active configuration")
			}
		})
	}
	allowedChildren := change(func(fields []store.CompoundFieldChild) []store.CompoundFieldChild {
		fields[0].Name = "供应商名称"
		fields[3].Options = append(slices.Clone(fields[3].Options), store.Option{ID: "bidding", Label: "新版竞价"})
		fields[0], fields[3] = fields[3], fields[0]
		return append(fields, store.CompoundFieldChild{ID: "terms", Name: "商务条款", Kind: "text"})
	})
	allowed := publish(allowedChildren)
	preview, err := previewDefinitionFixturePublication(ctx, repo, admin, project.ID, allowed.Revision)
	must(t, err)
	if len(preview.Issues) != 0 || !slices.Contains(preview.UpdatedTypeIDs, "purchase") {
		t.Fatalf("add, rename and reorder did not appear as a compatible definition update: %+v", preview)
	}
	adopted, err := publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, before.Revision, allowed.Revision)
	must(t, err)
	if !reflect.DeepEqual(adopted.Types[0].Fields[0].Children, allowedChildren) {
		t.Fatalf("adopted field lost child definitions or order: %+v", adopted.Types[0].Fields[0])
	}
	for _, old := range []store.Record{item, implicit} {
		current, err := updateRecordForTest(repo, ctx, admin, project.ID, old.ID, store.UpdateRecordInput{Revision: old.Revision,
			Values: fieldValue(`[{"vendor":"当前报价","terms":"新版已录入"}]`)})
		must(t, err)
		if len(current.FlowTransitions[0].Form.Fields[0].Children) != len(initialChildren) {
			t.Fatal("adopting the release changed the old instance's pinned form")
		}
		done := "done"
		input := store.UpdateRecordInput{Revision: current.Revision, Status: &done}
		if old.ID == item.ID {
			input.TransitionValues = fieldValue(`[{"vendor":"旧版审批补充"}]`)
		}
		completed, err := updateRecordForTest(repo, ctx, admin, project.ID, old.ID, input)
		must(t, err)
		var currentRows []map[string]string
		must(t, json.Unmarshal(completed.Values["bids"], &currentRows))
		if completed.Status != done || !reflect.DeepEqual(currentRows, []map[string]string{{"vendor": "当前报价", "terms": "新版已录入"}}) {
			t.Fatalf("old flow failed or overwrote values written under the current definition: %+v", completed)
		}
	}
	for _, old := range []store.Record{newChoiceImplicit, newChoiceExplicit} {
		current, err := updateRecordForTest(repo, ctx, admin, project.ID, old.ID, store.UpdateRecordInput{Revision: old.Revision,
			Values: fieldValue(`[{"vendor":"新选项报价","phase":"bidding"}]`)})
		must(t, err)
		done := "done"
		input := store.UpdateRecordInput{Revision: current.Revision, Status: &done}
		if old.ID == newChoiceExplicit.ID {
			input.TransitionValues = fieldValue(`[{"vendor":"旧版表单不能提交新版选项","phase":"bidding"}]`)
			_, err = updateRecordForTest(repo, ctx, admin, project.ID, old.ID, input)
			requireDomainError(t, err, http.StatusBadRequest, "invalid_field_option")
			input.TransitionValues = fieldValue(`[{"vendor":"旧版审批的选项补充","phase":"open"}]`)
		}
		completed, err := updateRecordForTest(repo, ctx, admin, project.ID, old.ID, input)
		must(t, err)
		var currentRows []map[string]string
		must(t, json.Unmarshal(completed.Values["bids"], &currentRows))
		if completed.Status != done || !reflect.DeepEqual(currentRows, []map[string]string{{"vendor": "新选项报价", "phase": "bidding"}}) {
			t.Fatalf("old flow failed or overwrote a new option on a shared child field: %+v", completed)
		}
	}
	review, err := readWorkItemRecordHistory(repo, ctx, admin, project.ID, newChoiceExplicit.ID, store.RecordPageQuery{})
	must(t, err)
	if !slices.ContainsFunc(review.Items, func(entry store.RecordHistoryEntry) bool {
		return slices.ContainsFunc(entry.Changes, func(change store.RecordHistoryChange) bool {
			return change.FieldID == "bids" && strings.Contains(string(change.After), "旧版审批的选项补充")
		})
	}) {
		t.Fatal("the accepted old choice was not retained as a historical submission")
	}
	for _, actor := range []store.Principal{admin, outsider} {
		history, err := readWorkItemRecordHistory(repo, ctx, actor, project.ID, item.ID, store.RecordPageQuery{})
		must(t, err)
		raw, err := json.Marshal(history)
		must(t, err)
		if strings.Contains(string(raw), "旧版审批补充") != (actor == admin) {
			t.Fatalf("pinned form submission not correctly scoped in history for %s", actor.MemberID)
		}
	}
	originalType := draft.Types[0]
	originalForm := draft.Forms[0]
	originalTransition := draft.Workflows[0].Transitions[0]
	draft.Types[0].FieldBindings = nil
	draft.Forms = nil
	draft.Workflows[0].Transitions[0].FormID = ""
	unbound := publish(allowedChildren)
	unboundConfig, err := publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, adopted.Revision, unbound.Revision)
	must(t, err)
	draft.Types[0] = originalType
	draft.Forms = []store.ProjectForm{originalForm}
	draft.Workflows[0].Transitions[0] = originalTransition
	incompatibleChildren := slices.Clone(allowedChildren)
	for i := range incompatibleChildren {
		if incompatibleChildren[i].ID == "vendor" {
			// Existing cell text would also validate as Markdown. It must not be reinterpreted.
			incompatibleChildren[i].Kind = "rich_text"
		}
	}
	rebound := publish(incompatibleChildren)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, unboundConfig.Revision, rebound.Revision)
	requireDomainError(t, err, http.StatusConflict, "historical_field_incompatible")
}

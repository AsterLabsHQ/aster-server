package server_test

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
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

func TestCompoundFieldCompatibilityOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	outsider := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "供应商报价复合字段")
	must(t, err)
	draft := configmodel.ProjectDefinition{}
	phase := configmodel.CompoundFieldChild{ID: "phase", Name: "阶段", Kind: "select", Options: []configmodel.Option{{ID: "open", Label: "可选"}, {ID: "hold", Label: "保留"}}}
	initialChildren := []configmodel.CompoundFieldChild{
		{ID: "vendor", Name: "供应方", Kind: "text", Required: true},
		{ID: "quote", Name: "报价", Kind: "number"},
		{ID: "tax", Name: "税费", Kind: "number"},
		phase,
	}
	draft.Fields = []configmodel.ProjectField{{ID: "bids", Key: "bids", Name: "报价明细", Kind: "compound", Children: initialChildren}}
	draft.Roles = []configmodel.ProjectRoleDefinition{{ID: "lead", Key: "lead", Name: "审核人"}}
	draft.Types = []configmodel.ProjectWorkItemType{{ID: "purchase", Key: "purchase", Name: "采购事项", RoleIDs: []string{"lead"},
		WorkflowIDs: []string{"buy"}, DefaultWorkflowID: "buy", FieldBindings: []configmodel.ProjectFieldBinding{
			{FieldID: "bids", ReadRoleIDs: []string{"lead"}, WriteRoleIDs: []string{"lead"}},
		},
	}}
	draft.Workflows = []configmodel.ProjectWorkflow{{ID: "buy", Key: "buy", Name: "采购审批", InitialStatusID: "todo",
		Statuses:    []configmodel.WorkflowStatus{{ID: "todo", Name: "待审批", Category: "todo"}, {ID: "done", Name: "已通过", Category: "done"}},
		Transitions: []configmodel.ProjectWorkflowTransition{{From: "todo", To: "done", RoleIDs: []string{"lead"}, FormID: "review"}},
	}}
	draft.Forms = []configmodel.ProjectForm{{ID: "review", Key: "review", Name: "审核报价", TypeID: "purchase", Context: "transition",
		Fields: []configmodel.ProjectFormField{{FieldID: "bids", Required: true}},
	}}
	publish := func(children []configmodel.CompoundFieldChild) configmodel.Template {
		t.Helper()
		draft.Fields[0].Children = children
		return publishAPITestTemplate(t, repo, admin, space.ID, draft)
	}
	initial := publish(initialChildren)
	project, err := createAPITestProjectFromTemplate(t, ctx, repo, admin, configmodel.CreateProjectInput{Name: "实际报价运行项目", SpaceID: space.ID}, initial)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, outsider.MemberID, "editor")
	must(t, err)
	getConfig := func() configmodel.ProjectConfig {
		t.Helper()
		config, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
		must(t, err)
		return config
	}
	fieldValue := func(raw string) map[string]json.RawMessage {
		return map[string]json.RawMessage{"bids": json.RawMessage(raw)}
	}
	create := func(title, raw string) workitemmodel.Record {
		t.Helper()
		item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "purchase", Title: title,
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
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	empty := create("报价未填", `[]`)

	read, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, outsider), project.ID, item.ID)
	must(t, err)
	if read.Values["bids"] != nil || len(read.FlowTransitions) != 1 || len(read.FlowTransitions[0].Form.Fields) != 0 {
		t.Fatalf("compound field appeared in unauthorized detail or pinned form: %+v", read)
	}
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, outsider), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
		Values: fieldValue(`[{"vendor":"未经授权修改"}]`)})
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	for _, check := range []struct {
		op    string
		actor testworld.Actor
		ids   []string
	}{
		{"is_set", admin, []string{item.ID, implicit.ID, newChoiceImplicit.ID, newChoiceExplicit.ID}}, {"is_empty", admin, []string{empty.ID}},
		{"is_set", outsider, nil}, {"is_empty", outsider, nil},
	} {
		result, err := repo.WorkItemQuery.QueryRecords(ctx, fieldQueryCaller(t, check.actor), project.ID, workitemquery.RecordQueryInput{TypeIDs: []string{"purchase"},
			Filter: &viewsmodel.RecordQueryFilter{Operator: check.op, FieldID: "bids"}})
		must(t, err)
		var ids []string
		for _, row := range result.Items {
			ids = append(ids, row.ID)
		}
		if !slices.Equal(slices.Sorted(slices.Values(ids)), slices.Sorted(slices.Values(check.ids))) {
			t.Fatalf("%s %s matched %v, want %v", check.actor.MemberID, check.op, ids, check.ids)
		}
	}
	for _, actor := range []testworld.Actor{admin, outsider} {
		result, err := repo.WorkItemQuery.ExportRecords(ctx, fieldQueryCaller(t, actor), project.ID, workitemquery.RecordExportInput{RecordIDs: []string{item.ID}, Columns: []string{"__title", "bids"}})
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
	masked, err := repo.WorkItemQuery.ExportRecords(ctx, fieldQueryCaller(t, outsider), project.ID, workitemquery.RecordExportInput{RecordIDs: []string{item.ID}, Columns: []string{"bids"}})
	must(t, err)
	maskedRows, err := csv.NewReader(bytes.NewReader(masked.CSV)).ReadAll()
	must(t, err)
	if !reflect.DeepEqual(maskedRows, [][]string{{"bids"}, {""}}) {
		t.Fatalf("single masked cell did not preserve the selected row: %v", maskedRows)
	}

	change := func(fn func([]configmodel.CompoundFieldChild) []configmodel.CompoundFieldChild) []configmodel.CompoundFieldChild {
		return fn(slices.Clone(initialChildren))
	}
	preparePreview := func(template configmodel.Template) (configmodel.ProjectDefinitionPublishPreview, error) {
		t.Helper()
		caller := definitionActorForAPITest(t, admin)
		current, err := repo.Definition.ProjectDefinitionDraft(ctx, caller, project.ID)
		if err != nil {
			return configmodel.ProjectDefinitionPublishPreview{}, err
		}
		saved, err := repo.Definition.SaveProjectDefinitionDraft(ctx, caller, project.ID, configmodel.SaveProjectDefinitionDraftInput{
			Revision: current.Revision, BaseProjectRevision: current.BaseProjectRevision, Configuration: fieldTemplateDefinition(t, repo, admin, template),
		})
		if err != nil {
			return configmodel.ProjectDefinitionPublishPreview{}, err
		}
		return repo.Definition.PreviewProjectDefinitionDraft(ctx, caller, project.ID, configmodel.PreviewProjectDefinitionDraftInput{
			Revision: saved.Revision, BaseProjectRevision: saved.BaseProjectRevision,
		})
	}
	before := getConfig()
	for _, check := range []struct {
		name string
		edit func([]configmodel.CompoundFieldChild) []configmodel.CompoundFieldChild
	}{
		{"remove populated child", func(fields []configmodel.CompoundFieldChild) []configmodel.CompoundFieldChild {
			return slices.Delete(fields, 1, 2)
		}},
		{"retype a numerically compatible populated child", func(fields []configmodel.CompoundFieldChild) []configmodel.CompoundFieldChild {
			fields[2].Kind = "percentage"
			return fields
		}},
		{"remove an option used only by an archived row", func(fields []configmodel.CompoundFieldChild) []configmodel.CompoundFieldChild {
			fields[3].Options = fields[3].Options[:1]
			return fields
		}},
		{"require a child absent from existing rows", func(fields []configmodel.CompoundFieldChild) []configmodel.CompoundFieldChild {
			return append(fields, configmodel.CompoundFieldChild{ID: "terms", Name: "商务条款", Kind: "text", Required: true})
		}},
	} {
		t.Run(check.name, func(t *testing.T) {
			version := publish(change(check.edit))
			preview, err := preparePreview(version)
			must(t, err)
			if !slices.ContainsFunc(preview.Issues, func(issue configmodel.ProjectDefinitionPublishIssue) bool {
				return issue.Code == "compound_field_in_use"
			}) {
				t.Fatalf("compatibility preview accepted a destructive change: %+v", preview)
			}
			_, err = adoptFieldTemplate(t, ctx, repo, admin, project.ID, before.Revision, version)
			requireDomainError(t, err, http.StatusConflict, "compound_field_in_use")
			if !reflect.DeepEqual(before, getConfig()) {
				t.Fatal("rejected adoption changed the active configuration")
			}
		})
	}
	allowedChildren := change(func(fields []configmodel.CompoundFieldChild) []configmodel.CompoundFieldChild {
		fields[0].Name = "供应商名称"
		fields[3].Options = append(slices.Clone(fields[3].Options), configmodel.Option{ID: "bidding", Label: "新版竞价"})
		fields[0], fields[3] = fields[3], fields[0]
		return append(fields, configmodel.CompoundFieldChild{ID: "terms", Name: "商务条款", Kind: "text"})
	})
	allowed := publish(allowedChildren)
	preview, err := preparePreview(allowed)
	must(t, err)
	if len(preview.Issues) != 0 || !slices.ContainsFunc(preview.AffectedTypes, func(impact configmodel.ProjectDefinitionPublishTypeImpact) bool { return impact.TypeID == "purchase" }) {
		t.Fatalf("add, rename and reorder did not appear as a compatible definition update: %+v", preview)
	}
	adopted, err := adoptFieldTemplate(t, ctx, repo, admin, project.ID, before.Revision, allowed)
	must(t, err)
	if !reflect.DeepEqual(adopted.Types[0].Fields[0].Children, allowedChildren) {
		t.Fatalf("adopted field lost child definitions or order: %+v", adopted.Types[0].Fields[0])
	}
	for _, old := range []workitemmodel.Record{item, implicit} {
		current, err := repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, old.ID, workitemtx.UpdateRecordTxInput{Revision: old.Revision,
			Values: fieldValue(`[{"vendor":"当前报价","terms":"新版已录入"}]`)})
		must(t, err)
		if len(current.FlowTransitions[0].Form.Fields[0].Children) != len(initialChildren) {
			t.Fatal("adopting the release changed the old instance's pinned form")
		}
		done := "done"
		input := workitemtx.UpdateRecordTxInput{Revision: current.Revision, Status: &done}
		if old.ID == item.ID {
			input.TransitionValues = fieldValue(`[{"vendor":"旧版审批补充"}]`)
		}
		completed, err := repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, old.ID, input)
		must(t, err)
		var currentRows []map[string]string
		must(t, json.Unmarshal(completed.Values["bids"], &currentRows))
		if completed.Status != done || !reflect.DeepEqual(currentRows, []map[string]string{{"vendor": "当前报价", "terms": "新版已录入"}}) {
			t.Fatalf("old flow failed or overwrote values written under the current definition: %+v", completed)
		}
	}
	for _, old := range []workitemmodel.Record{newChoiceImplicit, newChoiceExplicit} {
		current, err := repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, old.ID, workitemtx.UpdateRecordTxInput{Revision: old.Revision,
			Values: fieldValue(`[{"vendor":"新选项报价","phase":"bidding"}]`)})
		must(t, err)
		done := "done"
		input := workitemtx.UpdateRecordTxInput{Revision: current.Revision, Status: &done}
		if old.ID == newChoiceExplicit.ID {
			input.TransitionValues = fieldValue(`[{"vendor":"旧版表单不能提交新版选项","phase":"bidding"}]`)
			_, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, old.ID, input)
			requireDomainError(t, err, http.StatusBadRequest, "invalid_field_option")
			input.TransitionValues = fieldValue(`[{"vendor":"旧版审批的选项补充","phase":"open"}]`)
		}
		completed, err := repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, old.ID, input)
		must(t, err)
		var currentRows []map[string]string
		must(t, json.Unmarshal(completed.Values["bids"], &currentRows))
		if completed.Status != done || !reflect.DeepEqual(currentRows, []map[string]string{{"vendor": "新选项报价", "phase": "bidding"}}) {
			t.Fatalf("old flow failed or overwrote a new option on a shared child field: %+v", completed)
		}
	}
	review, err := repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, admin), project.ID, newChoiceExplicit.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if !slices.ContainsFunc(review.Items, func(entry workitemmodel.RecordHistoryEntry) bool {
		return slices.ContainsFunc(entry.Changes, func(change workitemmodel.RecordHistoryChange) bool {
			return change.FieldID == "bids" && strings.Contains(string(change.After), "旧版审批的选项补充")
		})
	}) {
		t.Fatal("the accepted old choice was not retained as a historical submission")
	}
	for _, actor := range []testworld.Actor{admin, outsider} {
		history, err := repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID, workitemmodel.RecordPageQuery{})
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
	unboundConfig, err := adoptFieldTemplate(t, ctx, repo, admin, project.ID, adopted.Revision, unbound)
	must(t, err)
	draft.Types[0] = originalType
	draft.Forms = []configmodel.ProjectForm{originalForm}
	draft.Workflows[0].Transitions[0] = originalTransition
	incompatibleChildren := slices.Clone(allowedChildren)
	for i := range incompatibleChildren {
		if incompatibleChildren[i].ID == "vendor" {
			// Existing cell text would also validate as Markdown. It must not be reinterpreted.
			incompatibleChildren[i].Kind = "rich_text"
		}
	}
	rebound := publish(incompatibleChildren)
	_, err = adoptFieldTemplate(t, ctx, repo, admin, project.ID, unboundConfig.Revision, rebound)
	requireDomainError(t, err, http.StatusConflict, "historical_field_incompatible")
}

func TestUpdateRecordFieldGroupOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	outsider := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "复合字段单组更新")
	must(t, err)
	draft := configmodel.ProjectDefinition{
		Fields: []configmodel.ProjectField{
			{ID: "bids", Key: "bids", Name: "报价明细", Kind: "compound", Children: []configmodel.CompoundFieldChild{
				{ID: "vendor", Name: "供应方", Kind: "text", Required: true},
				{ID: "quote", Name: "报价", Kind: "number"},
				{ID: "tier", Name: "档位", Kind: "select", Options: []configmodel.Option{{ID: "legacy", Label: "旧档"}, {ID: "std", Label: "标准"}}},
			}},
			{ID: "readonly_bids", Key: "readonly_bids", Name: "只读明细", Kind: "compound", Children: []configmodel.CompoundFieldChild{
				{ID: "item", Name: "项目", Kind: "text", Required: true},
			}},
			{ID: "req_bids", Key: "req_bids", Name: "必填明细", Kind: "compound", Children: []configmodel.CompoundFieldChild{
				{ID: "item", Name: "项目", Kind: "text", Required: true},
			}},
			{ID: "summary", Key: "summary", Name: "摘要", Kind: "text"},
		},
		Roles: []configmodel.ProjectRoleDefinition{{ID: "lead", Key: "lead", Name: "审核人", Multiple: true}},
		Types: []configmodel.ProjectWorkItemType{{
			ID: "purchase", Key: "purchase", Name: "采购", RoleIDs: []string{"lead"},
			WorkflowIDs: []string{"buy"}, DefaultWorkflowID: "buy",
			FieldBindings: []configmodel.ProjectFieldBinding{
				{FieldID: "bids", ReadRoleIDs: []string{"lead"}, WriteRoleIDs: []string{"lead"}},
				{FieldID: "readonly_bids", WriteRoleIDs: []string{"lead"}},
				{FieldID: "req_bids", Required: true},
				{FieldID: "summary"},
			},
		}},
		Workflows: []configmodel.ProjectWorkflow{{
			ID: "buy", Key: "buy", Name: "采购流程", InitialStatusID: "todo",
			Statuses: []configmodel.WorkflowStatus{{ID: "todo", Name: "待处理", Category: "todo"}},
		}},
	}
	tpl := publishAPITestTemplate(t, repo, admin, space.ID, draft)
	project, err := createAPITestProjectFromTemplate(t, ctx, repo, admin, configmodel.CreateProjectInput{Name: "单组并发项目", SpaceID: space.ID}, tpl)
	must(t, err)
	for _, m := range []testworld.Actor{editor, outsider} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, m.MemberID, "editor")
		must(t, err)
	}

	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "purchase", Title: "采购单",
		RoleAssignments: map[string][]string{"lead": {admin.MemberID, editor.MemberID}},
		Values: map[string]json.RawMessage{
			"bids":     json.RawMessage(`[{"vendor":"A","quote":10},{"vendor":"B","quote":20}]`),
			"req_bids": json.RawMessage(`[{"item":"R1"}]`),
		},
	}, "")
	must(t, err)

	// Non-compound field -> 400 field_is_not_compound.
	_, err = repo.WorkItems.UpdateRecordFieldGroup(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemmodel.UpdateRecordFieldGroupInput{
		FieldID: "summary", Action: workitemmodel.RecordFieldGroupAppend, Group: json.RawMessage(`{"vendor":"X"}`),
	})
	requireDomainError(t, err, http.StatusBadRequest, "field_is_not_compound")

	// Unreadable field and readable-but-read-only field -> 403 field_write_forbidden.
	_, err = repo.WorkItems.UpdateRecordFieldGroup(ctx, workItemActorForAPITest(t, outsider), project.ID, item.ID, workitemmodel.UpdateRecordFieldGroupInput{
		FieldID: "bids", Action: workitemmodel.RecordFieldGroupAppend, Group: json.RawMessage(`{"vendor":"X"}`),
	})
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	_, err = repo.WorkItems.UpdateRecordFieldGroup(ctx, workItemActorForAPITest(t, outsider), project.ID, item.ID, workitemmodel.UpdateRecordFieldGroupInput{
		FieldID: "readonly_bids", Action: workitemmodel.RecordFieldGroupAppend, Group: json.RawMessage(`{"item":"X"}`),
	})
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")

	// Two members simultaneously update DIFFERENT groups (0 vs 1): both succeed and preserve each other's change.
	idx0, idx1 := 0, 1
	start := make(chan struct{})
	var wg sync.WaitGroup
	errsBoth := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_, errsBoth[0] = repo.WorkItems.UpdateRecordFieldGroup(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemmodel.UpdateRecordFieldGroupInput{
			FieldID: "bids", Action: workitemmodel.RecordFieldGroupReplace, Index: &idx0,
			Expected: json.RawMessage(`{"quote":10.0,"vendor":"A"}`),
			Group:    json.RawMessage(`{"vendor":"A1","quote":15}`),
		})
	}()
	go func() {
		defer wg.Done()
		<-start
		_, errsBoth[1] = repo.WorkItems.UpdateRecordFieldGroup(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID, workitemmodel.UpdateRecordFieldGroupInput{
			FieldID: "bids", Action: workitemmodel.RecordFieldGroupReplace, Index: &idx1,
			Expected: json.RawMessage(`{"vendor":"B","quote":20}`),
			Group:    json.RawMessage(`{"vendor":"B1"}`),
		})
	}()
	close(start)
	wg.Wait()
	if errsBoth[0] != nil || errsBoth[1] != nil {
		t.Fatalf("concurrent updates to different groups failed: err0=%v err1=%v", errsBoth[0], errsBoth[1])
	}
	afterDiff, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID)
	must(t, err)
	var rows []map[string]any
	must(t, json.Unmarshal(afterDiff.Values["bids"], &rows))
	if len(rows) != 2 || rows[0]["vendor"] != "A1" || rows[1]["vendor"] != "B1" {
		t.Fatalf("different-group concurrent edits lost a change: %s", afterDiff.Values["bids"])
	}

	// Two members simultaneously update the SAME group (index 1, with null matching omitted quote): one succeeds, one gets 409 field_group_changed.
	startSame := make(chan struct{})
	errsSame := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-startSame
		_, errsSame[0] = repo.WorkItems.UpdateRecordFieldGroup(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemmodel.UpdateRecordFieldGroupInput{
			FieldID: "bids", Action: workitemmodel.RecordFieldGroupReplace, Index: &idx1,
			Expected: json.RawMessage(`{"vendor":"B1","quote":null}`),
			Group:    json.RawMessage(`{"vendor":"B-admin"}`),
		})
	}()
	go func() {
		defer wg.Done()
		<-startSame
		_, errsSame[1] = repo.WorkItems.UpdateRecordFieldGroup(ctx, workItemActorForAPITest(t, editor), project.ID, item.ID, workitemmodel.UpdateRecordFieldGroupInput{
			FieldID: "bids", Action: workitemmodel.RecordFieldGroupReplace, Index: &idx1,
			Expected: json.RawMessage(`{"vendor":"B1"}`),
			Group:    json.RawMessage(`{"vendor":"B-editor"}`),
		})
	}()
	close(startSame)
	wg.Wait()
	var succeeded, conflicted int
	for _, e := range errsSame {
		if e == nil {
			succeeded++
		} else {
			requireDomainError(t, e, http.StatusConflict, "field_group_changed")
			conflicted++
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("same-group concurrent edits expected 1 success + 1 conflict, got err0=%v err1=%v", errsSame[0], errsSame[1])
	}

	// Append a third group, then remove groups down to clearing the optional field.
	appended, err := repo.WorkItems.UpdateRecordFieldGroup(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemmodel.UpdateRecordFieldGroupInput{
		FieldID: "bids", Action: workitemmodel.RecordFieldGroupAppend, Group: json.RawMessage(`{"vendor":"C","quote":30}`),
	})
	must(t, err)
	var appendedRows []json.RawMessage
	must(t, json.Unmarshal(appended.Values["bids"], &appendedRows))
	if len(appendedRows) != 3 {
		t.Fatalf("append expected 3 rows, got %s", appended.Values["bids"])
	}
	for len(appendedRows) > 0 {
		lastIdx := len(appendedRows) - 1
		updated, err := repo.WorkItems.UpdateRecordFieldGroup(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemmodel.UpdateRecordFieldGroupInput{
			FieldID: "bids", Action: workitemmodel.RecordFieldGroupRemove, Index: &lastIdx, Expected: appendedRows[lastIdx],
		})
		must(t, err)
		if lastIdx == 0 {
			if updated.Values["bids"] != nil {
				t.Fatalf("removing last group of optional compound field did not clear field: %s", updated.Values["bids"])
			}
			appendedRows = nil
		} else {
			must(t, json.Unmarshal(updated.Values["bids"], &appendedRows))
		}
	}

	// Removing the last group of a required compound field fails with required_field.
	_, err = repo.WorkItems.UpdateRecordFieldGroup(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemmodel.UpdateRecordFieldGroupInput{
		FieldID: "req_bids", Action: workitemmodel.RecordFieldGroupRemove, Index: &idx0, Expected: json.RawMessage(`{"item":"R1"}`),
	})
	requireDomainError(t, err, http.StatusBadRequest, "required_field")

	// Disabled option retained in another group stays valid; adding a new disabled option is rejected.
	optItem, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "purchase", Title: "含旧档位采购单",
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}},
		Values: map[string]json.RawMessage{
			"bids":     json.RawMessage(`[{"vendor":"Old","tier":"legacy"},{"vendor":"New","tier":"std"}]`),
			"req_bids": json.RawMessage(`[{"item":"R1"}]`),
		},
	}, "")
	must(t, err)
	draftDisabled := draft
	draftDisabled.Fields = slices.Clone(draft.Fields)
	draftDisabled.Fields[0].Children = slices.Clone(draft.Fields[0].Children)
	draftDisabled.Fields[0].Children[2].Options = []configmodel.Option{{ID: "legacy", Label: "旧档", Disabled: true}, {ID: "std", Label: "标准"}}
	cfgBefore, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	tplDisabled := publishAPITestTemplate(t, repo, admin, space.ID, draftDisabled)
	_, err = adoptFieldTemplate(t, ctx, repo, admin, project.ID, cfgBefore.Revision, tplDisabled)
	must(t, err)
	_, err = repo.WorkItems.UpdateRecordFieldGroup(ctx, workItemActorForAPITest(t, admin), project.ID, optItem.ID, workitemmodel.UpdateRecordFieldGroupInput{
		FieldID: "bids", Action: workitemmodel.RecordFieldGroupReplace, Index: &idx1,
		Expected: json.RawMessage(`{"vendor":"New","tier":"std"}`),
		Group:    json.RawMessage(`{"vendor":"New2","tier":"std"}`),
	})
	must(t, err)
	_, err = repo.WorkItems.UpdateRecordFieldGroup(ctx, workItemActorForAPITest(t, admin), project.ID, optItem.ID, workitemmodel.UpdateRecordFieldGroupInput{
		FieldID: "bids", Action: workitemmodel.RecordFieldGroupAppend,
		Group: json.RawMessage(`{"vendor":"Bad","tier":"legacy"}`),
	})
	requireDomainError(t, err, http.StatusBadRequest, "field_option_disabled")

	// Frozen item refuses update-field-group identically to ordinary update.
	_, err = repo.WorkItems.FreezeRecord(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemmodel.FreezeRecordInput{
		Revision: lifecycleFixtureRevision(t, repo, admin, project.ID, item.ID),
	})
	must(t, err)
	_, err = repo.WorkItems.UpdateRecordFieldGroup(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemmodel.UpdateRecordFieldGroupInput{
		FieldID: "bids", Action: workitemmodel.RecordFieldGroupAppend, Group: json.RawMessage(`{"vendor":"Frozen"}`),
	})
	requireDomainError(t, err, http.StatusConflict, "record_frozen")
}

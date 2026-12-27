package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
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

func TestTypedFieldRuntimeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	const removedMember = "lin"
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "类型字段与人员引用")
	must(t, err)
	draft := projectfixture.NodeFlowDefinition()
	labels := []configmodel.Option{{ID: "alpha", Label: "First Label"}, {ID: "beta", Label: "Second Label"}}
	draft.Fields = append(draft.Fields,
		configmodel.ProjectField{ID: "contact", Key: "contact", Name: "联系人", Kind: "member"},
		configmodel.ProjectField{ID: "review-team", Key: "review-team", Name: "参考成员", Kind: "multi_member"},
		configmodel.ProjectField{ID: "labels", Key: "labels", Name: "标签", Kind: "multi_select", Options: labels},
		configmodel.ProjectField{ID: "private-labels", Key: "private-labels", Name: "受限标签", Kind: "multi_select", Options: []configmodel.Option{{ID: "staff", Label: "Hidden Label"}}},
		configmodel.ProjectField{ID: "due-date", Key: "due-date", Name: "截止日", Kind: "date"},
		configmodel.ProjectField{ID: "window", Key: "window", Name: "日期范围", Kind: "date_range"},
		configmodel.ProjectField{ID: "completion", Key: "completion", Name: "完成度", Kind: "percentage"},
		configmodel.ProjectField{ID: "resource-url", Key: "resource-url", Name: "链接", Kind: "url"})
	for _, field := range []string{"contact", "review-team", "labels", "due-date", "window", "completion", "resource-url"} {
		draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: field})
	}
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "private-labels", ReadRoleIDs: []string{"lead"}})
	draft.Types[0].WorkflowIDs = append(draft.Types[0].WorkflowIDs, "status-flow")
	draft.Types = append(draft.Types, configmodel.ProjectWorkItemType{ID: "private-record", Key: "private-record", Name: "仅参与人员可见", Visibility: "participants",
		FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "contact"}}})
	draft.Forms[0].Fields = append(draft.Forms[0].Fields, configmodel.ProjectFormField{FieldID: "contact"})
	draft.Forms = append(draft.Forms, configmodel.ProjectForm{ID: "status-form", Key: "status-form", Name: "状态表单", TypeID: "delivery", Context: "transition",
		Fields: []configmodel.ProjectFormField{{FieldID: "review-team"}}})
	draft.Workflows = append(draft.Workflows, configmodel.ProjectWorkflow{ID: "status-flow", Key: "status-flow", Name: "状态流转", InitialStatusID: "intended",
		Statuses:    []configmodel.WorkflowStatus{{ID: "intended", Name: "预备", Category: "todo"}, {ID: "passed", Name: "通过", Category: "done"}},
		Transitions: []configmodel.ProjectWorkflowTransition{{From: "intended", To: "passed", FormID: "status-form"}}})
	release := publishAPITestTemplate(t, repo, admin, space.ID, draft)
	project, err := createAPITestProjectFromTemplate(t, ctx, repo, admin, configmodel.CreateProjectInput{Name: "类型字段运行时", SpaceID: space.ID}, release)
	must(t, err)
	for _, id := range []string{removedMember, reader.MemberID} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, id, "editor")
		must(t, err)
	}
	create := func(input workitemmodel.CreateWorkItemInput, key string) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, input, key)
		must(t, err)
		return record
	}
	input := workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "有类型字段", Values: map[string]json.RawMessage{
		"contact": json.RawMessage(`"lin"`), "review-team": json.RawMessage(`["zhou","lin"]`), "labels": json.RawMessage(`["alpha","beta"]`),
		"private-labels": json.RawMessage(`["staff"]`), "due-date": json.RawMessage(`"2026-02-28"`),
		"window": json.RawMessage(`{"startDate":"2026-02-18","endDate":"2026-02-28"}`), "completion": json.RawMessage(`25.125`),
		"resource-url": json.RawMessage(`"https://example.test/Docs_%2F"`),
	}}
	item := create(input, "typed-field-cache")
	if len(item.AssigneeIDs) != 0 || len(item.RoleAssignments) != 0 {
		t.Fatal("descriptive member fields became assignments")
	}
	empty := create(workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "空集合", Values: map[string]json.RawMessage{
		"labels": json.RawMessage(`[]`), "review-team": json.RawMessage(`[]`), "due-date": json.RawMessage(`"2026-02-27"`),
	}}, "")
	private := create(workitemmodel.CreateWorkItemInput{TypeID: "private-record", Title: "权限记录", Values: map[string]json.RawMessage{"contact": json.RawMessage(`"zhou"`)}}, "")
	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, reader), project.ID, private.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")

	queryIDs := func(actor testworld.Actor, filter *viewsmodel.RecordQueryFilter, viewID string, want ...string) {
		t.Helper()
		page, err := repo.WorkItemQuery.QueryRecords(ctx, fieldQueryCaller(t, actor), project.ID, workitemquery.RecordQueryInput{TypeIDs: []string{"delivery"}, Filter: filter, ViewID: viewID})
		must(t, err)
		ids := make([]string, 0, len(page.Items))
		for _, record := range page.Items {
			ids = append(ids, record.ID)
		}
		if !slices.Equal(ids, want) {
			t.Fatalf("filter %+v, view %s returned %v, wanted %v", filter, viewID, ids, want)
		}
	}
	for _, filter := range []viewsmodel.RecordQueryFilter{
		{FieldID: "labels", Operator: "contains", Value: json.RawMessage(`"beta"`)},
		{FieldID: "labels", Operator: "eq", Value: json.RawMessage(`["alpha","beta"]`)},
		{FieldID: "labels", Operator: "ne", Value: json.RawMessage(`["beta","alpha"]`)},
		{FieldID: "review-team", Operator: "contains", Value: json.RawMessage(`"lin"`)},
		{FieldID: "contact", Operator: "eq", Value: json.RawMessage(`"lin"`)},
		{FieldID: "due-date", Operator: "gt", Value: json.RawMessage(`"2026-02-27"`)},
		{FieldID: "window", Operator: "eq", Value: json.RawMessage(`{"endDate":"2026-02-28","startDate":"2026-02-18"}`)},
		{FieldID: "completion", Operator: "gt", Value: json.RawMessage(`2.5e1`)},
		{FieldID: "resource-url", Operator: "contains", Value: json.RawMessage(`"_%2f"`)},
	} {
		queryIDs(reader, &filter, "", item.ID)
	}
	queryIDs(reader, &viewsmodel.RecordQueryFilter{FieldID: "labels", Operator: "is_empty"}, "", empty.ID)
	queryIDs(reader, &viewsmodel.RecordQueryFilter{FieldID: "review-team", Operator: "is_set"}, "", item.ID)
	protected := &viewsmodel.RecordQueryFilter{FieldID: "private-labels", Operator: "contains", Value: json.RawMessage(`"staff"`)}
	queryIDs(admin, protected, "", item.ID)
	queryIDs(reader, protected, "")
	queryIDs(reader, &viewsmodel.RecordQueryFilter{FieldID: "private-labels", Operator: "is_empty"}, "")
	for _, filter := range []viewsmodel.RecordQueryFilter{
		{FieldID: "due-date", Operator: "gte", Value: json.RawMessage(`"2026-02-29"`)},
		{FieldID: "window", Operator: "eq", Value: json.RawMessage(`{"startDate":"2026-02-18","endDate":"2026-02-28"}false`)},
		{FieldID: "labels", Operator: "contains", Value: json.RawMessage(`"missing-option"`)},
		{FieldID: "review-team", Operator: "eq", Value: json.RawMessage(`["lin","lin"]`)},
	} {
		_, err = repo.WorkItemQuery.QueryRecords(ctx, fieldQueryCaller(t, reader), project.ID, workitemquery.RecordQueryInput{TypeIDs: []string{"delivery"}, Filter: &filter})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_record_filter")
	}
	view := func(search string) string {
		t.Helper()
		result, err := repo.Views.CreateView(ctx, viewsActorForAPITest(t, admin), project.ID, viewsmodel.ViewInput{Name: search, Search: search, TypeID: "delivery", Mode: "list", Visibility: "shared"})
		must(t, err)
		return result.ID
	}
	queryIDs(reader, nil, view("Second Label"), item.ID)
	privateView := view("Hidden Label")
	queryIDs(admin, nil, privateView, item.ID)
	queryIDs(reader, nil, privateView)

	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, removedMember))
	replayed := create(input, "typed-field-cache")
	if replayed.ID != item.ID {
		t.Fatal("replay revalidated a historical member reference or changed record identity")
	}
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, input, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_member_reference")
	queryIDs(reader, &viewsmodel.RecordQueryFilter{FieldID: "review-team", Operator: "contains", Value: json.RawMessage(`"lin"`)}, "", item.ID)
	newMembers, err := json.Marshal([]string{admin.MemberID, removedMember, reader.MemberID})
	must(t, err)
	updated, err := repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision, Values: map[string]json.RawMessage{
		"contact": json.RawMessage(`"lin"`), "review-team": newMembers,
	}})
	must(t, err)
	if string(updated.Values["contact"]) != `"lin"` || updated.Revision != item.Revision+1 {
		t.Fatalf("historical reference did not survive applicable updates: %+v", updated)
	}
	historyBefore, err := repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, admin), project.ID, empty.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, empty.ID, workitemtx.UpdateRecordTxInput{Revision: empty.Revision, Values: map[string]json.RawMessage{
		"review-team": json.RawMessage(`["lin"]`),
	}})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_member_reference")
	unchanged, err := repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, admin), project.ID, empty.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(unchanged.Items) != len(historyBefore.Items) || len(unchanged.Items) == 0 || unchanged.Items[0].ID != historyBefore.Items[0].ID {
		t.Fatalf("rejected update wrote audit: %+v", unchanged.Items)
	}

	node := create(workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "人员节点", RoleAssignments: map[string][]string{"lead": {admin.MemberID}}}, "")
	nodeInput := workitemmodel.RecordNodeActionInput{Revision: automationNodeActionRevision(t, repo, admin, project.ID, node.ID, "intake"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{
		"extended": json.RawMessage(`true`), "contact": json.RawMessage(`"lin"`),
	}}
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, node.ID, "intake", nodeInput)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_member_reference")
	nodeInput.Values["contact"] = json.RawMessage(`"zhou"`)
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, node.ID, "intake", nodeInput)
	must(t, err)

	status := create(workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "人员状态表单", WorkflowID: "status-flow"}, "")
	passed := "passed"
	transition := workitemtx.UpdateRecordTxInput{Revision: status.Revision, Status: &passed, TransitionValues: map[string]json.RawMessage{
		"review-team": json.RawMessage(`["lin"]`),
	}}
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, status.ID, transition)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_member_reference")
	transition.TransitionValues["review-team"] = json.RawMessage(`["zhou"]`)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, status.ID, transition)
	must(t, err)

	t.Run("legacy project current member fields and option scope", func(t *testing.T) {
		exerciseLegacyTypedFieldReferences(t, repo, admin)
	})
	t.Run("historical forms cannot turn text or choices into live member references", func(t *testing.T) {
		exercisePinnedMemberFieldProvenance(t, repo, admin)
	})
}

func exerciseLegacyTypedFieldReferences(t *testing.T, repo *projectfixture.World, admin testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	project, err := createAPITestProjectInOwnSpace(t, repo, admin, configmodel.CreateProjectInput{Name: "旧项目类型字段"})
	must(t, err)
	definition := configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{{ID: "entry", Key: "entry", Name: "记录", FieldBindings: []configmodel.ProjectFieldBinding{
			{FieldID: "contact"}, {FieldID: "labels"},
		}}},
		Fields: []configmodel.ProjectField{
			{ID: "contact", Key: "contact", Name: "联系人", Kind: "member"},
			{ID: "labels", Key: "labels", Name: "标签", Kind: "multi_select", Options: []configmodel.Option{{ID: "tag", Label: "Tag"}}},
		},
	}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	input := workitemmodel.CreateWorkItemInput{TypeID: "entry", Title: "旧项目记录", Values: map[string]json.RawMessage{
		"contact": json.RawMessage(`"zhou"`), "labels": json.RawMessage(`["tag"]`),
	}}
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, input, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_member_reference")
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, "zhou", "editor")
	must(t, err)
	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, input, "")
	must(t, err)
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, "zhou"))
	update := workitemtx.UpdateRecordTxInput{Revision: item.Revision, Values: map[string]json.RawMessage{"labels": json.RawMessage(`["unknown"]`)}}
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, update)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_field_option")
	update.Values["labels"] = json.RawMessage(`[]`)
	modified, err := repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, update)
	must(t, err)
	if string(modified.Values["contact"]) != `"zhou"` || string(modified.Values["labels"]) != `[]` {
		t.Fatalf("legacy update lost historical member field or empty array: %+v", modified.Values)
	}
}

func exercisePinnedMemberFieldProvenance(t *testing.T, repo *projectfixture.World, admin testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "固定表单类型边界")
	must(t, err)
	draft := projectfixture.NodeFlowDefinition()
	draft.Fields = append(draft.Fields,
		configmodel.ProjectField{ID: "old-staff", Key: "old-staff", Name: "人员编码", Kind: "member"},
		configmodel.ProjectField{ID: "old-text", Key: "old-text", Name: "引用", Kind: "text"},
		configmodel.ProjectField{ID: "old-choices", Key: "old-choices", Name: "候选", Kind: "multi_select", Options: []configmodel.Option{{ID: "outside", Label: "Outside"}}})
	formFields := []configmodel.ProjectFormField{{FieldID: "old-staff", Required: true}, {FieldID: "old-text"}, {FieldID: "old-choices"}}
	for _, field := range formFields {
		draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: field.FieldID})
	}
	draft.Types[0].WorkflowIDs = append(draft.Types[0].WorkflowIDs, "status-flow")
	draft.Forms[0].Fields = append(draft.Forms[0].Fields, formFields...)
	draft.Forms = append(draft.Forms, configmodel.ProjectForm{ID: "status-form", Key: "status-form", Name: "状态表单", TypeID: "delivery", Context: "transition", Fields: formFields})
	draft.Workflows = append(draft.Workflows, configmodel.ProjectWorkflow{ID: "status-flow", Key: "status-flow", Name: "状态流转", InitialStatusID: "pending",
		Statuses:    []configmodel.WorkflowStatus{{ID: "pending", Name: "待处理", Category: "todo"}, {ID: "passed", Name: "已通过", Category: "done"}},
		Transitions: []configmodel.ProjectWorkflowTransition{{From: "pending", To: "passed", FormID: "status-form"}}})
	first := publishAPITestTemplate(t, repo, admin, space.ID, draft)
	project, err := createAPITestProjectFromTemplate(t, ctx, repo, admin, configmodel.CreateProjectInput{Name: "固定表单兼容", SpaceID: space.ID}, first)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, "zhou", "editor")
	must(t, err)
	create := func(workflow string) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: workflow, WorkflowID: workflow,
			RoleAssignments: map[string][]string{"lead": {admin.MemberID}}}, "")
		must(t, err)
		return record
	}
	node, status, retired := create("delivery-flow"), create("status-flow"), create("delivery-flow")
	draft = fieldTemplateDefinition(t, repo, admin, first)
	for i := range draft.Fields {
		field := &draft.Fields[i]
		switch field.ID {
		case "old-staff":
			field.Kind = "text"
		case "old-text":
			field.Kind = "member"
		case "old-choices":
			field.Kind, field.Options = "multi_member", nil
		}
	}
	second := publishAPITestTemplate(t, repo, admin, space.ID, draft)
	adopted, err := adoptFieldTemplate(t, ctx, repo, admin, project.ID, 1, second)
	must(t, err)
	for _, record := range []*workitemmodel.Record{&node, &status, &retired} {
		*record, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision,
			Values: map[string]json.RawMessage{"old-staff": json.RawMessage(`"outside"`)}})
		must(t, err)
	}
	for _, record := range []workitemmodel.Record{node, status} {
		t.Run(record.WorkflowID, func(t *testing.T) {
			values := map[string]json.RawMessage{}
			invoke := func() error {
				if record.HasNodeFlow {
					values["extended"] = json.RawMessage(`true`)
					_, err := repo.Nodes.ActOnRecordNode(t.Context(), workItemActorForAPITest(t, admin), project.ID, record.ID, "intake",
						workitemmodel.RecordNodeActionInput{Revision: automationNodeActionRevision(t, repo, admin, project.ID, record.ID, "intake"), Attempt: 1, Action: "confirm", Values: values})
					return err
				}
				passed := "passed"
				_, err := repo.WorkItems.UpdateRecord(t.Context(), workItemActorForAPITest(t, admin), project.ID, record.ID,
					workitemtx.UpdateRecordTxInput{Revision: record.Revision, Status: &passed, TransitionValues: values})
				return err
			}
			requireDomainError(t, invoke(), http.StatusBadRequest, "invalid_member_reference")
			values["old-staff"] = json.RawMessage(`"outside"`)
			requireDomainError(t, invoke(), http.StatusBadRequest, "invalid_member_reference")
			values["old-staff"], values["old-text"], values["old-choices"] = json.RawMessage(`"zhou"`), json.RawMessage(`"outside"`), json.RawMessage(`["outside"]`)
			must(t, invoke())
			live, err := repo.WorkItems.Record(t.Context(), workItemActorForAPITest(t, admin), project.ID, record.ID)
			must(t, err)
			if live.Revision != record.Revision+1 || string(live.Values["old-staff"]) != `"outside"` || live.Values["old-text"] != nil || live.Values["old-choices"] != nil {
				t.Fatalf("a cross-kind form wrote live attributes: %+v", live.Values)
			}
			history, err := repo.WorkItems.RecordHistory(t.Context(), workItemActorForAPITest(t, admin), project.ID, record.ID, workitemmodel.RecordPageQuery{})
			must(t, err)
			for _, field := range []string{"old-staff", "old-text", "old-choices"} {
				if !slices.ContainsFunc(history.Items, func(event workitemmodel.RecordHistoryEntry) bool {
					return slices.ContainsFunc(event.Changes, func(change workitemmodel.RecordHistoryChange) bool {
						return change.FieldID == field && string(change.After) == string(values[field])
					})
				}) {
					t.Fatalf("missing historical form value for %s: %+v", field, history.Items)
				}
			}
		})
	}
	// The remaining old node form has no live field kind after unbinding.
	draft = fieldTemplateDefinition(t, repo, admin, second)
	draft.Types[0].FieldBindings = slices.DeleteFunc(draft.Types[0].FieldBindings, func(binding configmodel.ProjectFieldBinding) bool { return binding.FieldID == "old-staff" })
	for i := range draft.Forms {
		draft.Forms[i].Fields = slices.DeleteFunc(draft.Forms[i].Fields, func(field configmodel.ProjectFormField) bool { return field.FieldID == "old-staff" })
	}
	third := publishAPITestTemplate(t, repo, admin, space.ID, draft)
	_, err = adoptFieldTemplate(t, ctx, repo, admin, project.ID, adopted.Revision, third)
	must(t, err)
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, retired.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: automationNodeActionRevision(t, repo, admin, project.ID, retired.ID, "intake"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage(`true`)},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_member_reference")
}

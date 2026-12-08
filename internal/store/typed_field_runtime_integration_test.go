package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseTypedFieldRuntime(t *testing.T, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	reader := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	const removedMember = "lin"
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "类型字段与人员引用")
	must(t, err)
	draft := nodeFlowConfiguration()
	labels := []store.Option{{ID: "alpha", Label: "First Label"}, {ID: "beta", Label: "Second Label"}}
	draft.Fields = append(draft.Fields,
		store.ProjectField{ID: "contact", Key: "contact", Name: "联系人", Kind: "member"},
		store.ProjectField{ID: "review-team", Key: "review-team", Name: "参考成员", Kind: "multi_member"},
		store.ProjectField{ID: "labels", Key: "labels", Name: "标签", Kind: "multi_select", Options: labels},
		store.ProjectField{ID: "private-labels", Key: "private-labels", Name: "受限标签", Kind: "multi_select", Options: []store.Option{{ID: "staff", Label: "Hidden Label"}}},
		store.ProjectField{ID: "due-date", Key: "due-date", Name: "截止日", Kind: "date"},
		store.ProjectField{ID: "window", Key: "window", Name: "日期范围", Kind: "date_range"},
		store.ProjectField{ID: "completion", Key: "completion", Name: "完成度", Kind: "percentage"},
		store.ProjectField{ID: "resource-url", Key: "resource-url", Name: "链接", Kind: "url"})
	for _, field := range []string{"contact", "review-team", "labels", "due-date", "window", "completion", "resource-url"} {
		draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, store.ProjectFieldBinding{FieldID: field})
	}
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, store.ProjectFieldBinding{FieldID: "private-labels", ReadRoleIDs: []string{"lead"}})
	draft.Types[0].WorkflowIDs = append(draft.Types[0].WorkflowIDs, "status-flow")
	draft.Types = append(draft.Types, store.ProjectWorkItemType{ID: "private-record", Key: "private-record", Name: "仅参与人员可见", Visibility: "participants",
		FieldBindings: []store.ProjectFieldBinding{{FieldID: "contact"}}})
	draft.Forms[0].Fields = append(draft.Forms[0].Fields, store.ProjectFormField{FieldID: "contact"})
	draft.Forms = append(draft.Forms, store.ProjectForm{ID: "status-form", Key: "status-form", Name: "状态表单", TypeID: "delivery", Context: "transition",
		Fields: []store.ProjectFormField{{FieldID: "review-team"}}})
	draft.Workflows = append(draft.Workflows, store.ProjectWorkflow{ID: "status-flow", Key: "status-flow", Name: "状态流转", InitialStatusID: "intended",
		Statuses:    []store.WorkflowStatus{{ID: "intended", Name: "预备", Category: "todo"}, {ID: "passed", Name: "通过", Category: "done"}},
		Transitions: []store.ProjectWorkflowTransition{{From: "intended", To: "passed", FormID: "status-form"}}})
	release := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "类型字段运行时", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, id := range []string{removedMember, reader.MemberID} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, id, "editor")
		must(t, err)
	}
	create := func(input store.CreateRecordInput, key string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, input, key)
		must(t, err)
		return record
	}
	input := store.CreateRecordInput{TypeID: "delivery", Title: "有类型字段", Values: map[string]json.RawMessage{
		"contact": json.RawMessage(`"lin"`), "review-team": json.RawMessage(`["zhou","lin"]`), "labels": json.RawMessage(`["alpha","beta"]`),
		"private-labels": json.RawMessage(`["staff"]`), "due-date": json.RawMessage(`"2026-02-28"`),
		"window": json.RawMessage(`{"startDate":"2026-02-18","endDate":"2026-02-28"}`), "completion": json.RawMessage(`25.125`),
		"resource-url": json.RawMessage(`"https://example.test/Docs_%2F"`),
	}}
	item := create(input, "typed-field-cache")
	if len(item.AssigneeIDs) != 0 || len(item.RoleAssignments) != 0 {
		t.Fatal("descriptive member fields became assignments")
	}
	empty := create(store.CreateRecordInput{TypeID: "delivery", Title: "空集合", Values: map[string]json.RawMessage{
		"labels": json.RawMessage(`[]`), "review-team": json.RawMessage(`[]`), "due-date": json.RawMessage(`"2026-02-27"`),
	}}, "")
	private := create(store.CreateRecordInput{TypeID: "private-record", Title: "权限记录", Values: map[string]json.RawMessage{"contact": json.RawMessage(`"zhou"`)}}, "")
	_, err = readWorkItemRecord(repo, ctx, reader, project.ID, private.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")

	queryIDs := func(actor store.Principal, filter *store.RecordQueryFilter, viewID string, want ...string) {
		t.Helper()
		page, err := queryRecords(repo, ctx, actor, project.ID, store.RecordQueryInput{TypeIDs: []string{"delivery"}, Filter: filter, ViewID: viewID})
		must(t, err)
		ids := make([]string, 0, len(page.Items))
		for _, record := range page.Items {
			ids = append(ids, record.ID)
		}
		if !slices.Equal(ids, want) {
			t.Fatalf("filter %+v, view %s returned %v, wanted %v", filter, viewID, ids, want)
		}
	}
	for _, filter := range []store.RecordQueryFilter{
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
	queryIDs(reader, &store.RecordQueryFilter{FieldID: "labels", Operator: "is_empty"}, "", empty.ID)
	queryIDs(reader, &store.RecordQueryFilter{FieldID: "review-team", Operator: "is_set"}, "", item.ID)
	protected := &store.RecordQueryFilter{FieldID: "private-labels", Operator: "contains", Value: json.RawMessage(`"staff"`)}
	queryIDs(admin, protected, "", item.ID)
	queryIDs(reader, protected, "")
	queryIDs(reader, &store.RecordQueryFilter{FieldID: "private-labels", Operator: "is_empty"}, "")
	for _, filter := range []store.RecordQueryFilter{
		{FieldID: "due-date", Operator: "gte", Value: json.RawMessage(`"2026-02-29"`)},
		{FieldID: "window", Operator: "eq", Value: json.RawMessage(`{"startDate":"2026-02-18","endDate":"2026-02-28"}false`)},
		{FieldID: "labels", Operator: "contains", Value: json.RawMessage(`"missing-option"`)},
		{FieldID: "review-team", Operator: "eq", Value: json.RawMessage(`["lin","lin"]`)},
	} {
		_, err = queryRecords(repo, ctx, reader, project.ID, store.RecordQueryInput{TypeIDs: []string{"delivery"}, Filter: &filter})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_record_filter")
	}
	view := func(search string) string {
		t.Helper()
		result, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{Name: search, Search: search, TypeID: "delivery", Mode: "list", Visibility: "shared"})
		must(t, err)
		return result.ID
	}
	queryIDs(reader, nil, view("Second Label"), item.ID)
	privateView := view("Hidden Label")
	queryIDs(admin, nil, privateView, item.ID)
	queryIDs(reader, nil, privateView)

	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, removedMember))
	replayed := create(input, "typed-field-cache")
	if replayed.ID != item.ID {
		t.Fatal("replay revalidated a historical member reference or changed record identity")
	}
	_, err = createRecordForTest(repo, ctx, admin, project.ID, input, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_member_reference")
	queryIDs(reader, &store.RecordQueryFilter{FieldID: "review-team", Operator: "contains", Value: json.RawMessage(`"lin"`)}, "", item.ID)
	newMembers, err := json.Marshal([]string{admin.MemberID, removedMember, reader.MemberID})
	must(t, err)
	updated, err := updateRecordForTest(repo, ctx, admin, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision, Values: map[string]json.RawMessage{
		"contact": json.RawMessage(`"lin"`), "review-team": newMembers,
	}})
	must(t, err)
	if string(updated.Values["contact"]) != `"lin"` || updated.Revision != item.Revision+1 {
		t.Fatalf("historical reference did not survive applicable updates: %+v", updated)
	}
	historyBefore, err := readWorkItemRecordHistory(repo, ctx, admin, project.ID, empty.ID, store.RecordPageQuery{})
	must(t, err)
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, empty.ID, store.UpdateRecordInput{Revision: empty.Revision, Values: map[string]json.RawMessage{
		"review-team": json.RawMessage(`["lin"]`),
	}})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_member_reference")
	unchanged, err := readWorkItemRecordHistory(repo, ctx, admin, project.ID, empty.ID, store.RecordPageQuery{})
	must(t, err)
	if len(unchanged.Items) != len(historyBefore.Items) || len(unchanged.Items) == 0 || unchanged.Items[0].ID != historyBefore.Items[0].ID {
		t.Fatalf("rejected update wrote audit: %+v", unchanged.Items)
	}

	node := create(store.CreateRecordInput{TypeID: "delivery", Title: "人员节点", RoleAssignments: map[string][]string{"lead": {admin.MemberID}}}, "")
	nodeInput := store.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo, admin, project.ID, node.ID, "intake"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{
		"extended": json.RawMessage(`true`), "contact": json.RawMessage(`"lin"`),
	}}
	_, err = repo.ActOnRecordNode(ctx, admin, project.ID, node.ID, "intake", nodeInput)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_member_reference")
	nodeInput.Values["contact"] = json.RawMessage(`"zhou"`)
	_, err = repo.ActOnRecordNode(ctx, admin, project.ID, node.ID, "intake", nodeInput)
	must(t, err)

	status := create(store.CreateRecordInput{TypeID: "delivery", Title: "人员状态表单", WorkflowID: "status-flow"}, "")
	passed := "passed"
	transition := store.UpdateRecordInput{Revision: status.Revision, Status: &passed, TransitionValues: map[string]json.RawMessage{
		"review-team": json.RawMessage(`["lin"]`),
	}}
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, status.ID, transition)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_member_reference")
	transition.TransitionValues["review-team"] = json.RawMessage(`["zhou"]`)
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, status.ID, transition)
	must(t, err)

	t.Run("legacy project current member fields and option scope", func(t *testing.T) {
		exerciseLegacyTypedFieldReferences(t, repo, admin)
	})
	t.Run("historical forms cannot turn text or choices into live member references", func(t *testing.T) {
		exercisePinnedMemberFieldProvenance(t, repo, admin)
	})
}

func exerciseLegacyTypedFieldReferences(t *testing.T, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "旧项目类型字段"})
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.Types = []store.Type{{ID: "entry", Key: "entry", Name: "记录", Fields: []store.Field{
		{ID: "contact", Key: "contact", Name: "联系人", Kind: "member"},
		{ID: "labels", Key: "labels", Name: "标签", Kind: "multi_select", Options: []store.Option{{ID: "tag", Label: "Tag"}}},
	}}}
	_, err = publishRuntimeTypeFixture(ctx, repo, admin, project.ID, config)
	must(t, err)
	input := store.CreateRecordInput{TypeID: "entry", Title: "旧项目记录", Values: map[string]json.RawMessage{
		"contact": json.RawMessage(`"zhou"`), "labels": json.RawMessage(`["tag"]`),
	}}
	_, err = createRecordForTest(repo, ctx, admin, project.ID, input, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_member_reference")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, "zhou", "editor")
	must(t, err)
	item, err := createRecordForTest(repo, ctx, admin, project.ID, input, "")
	must(t, err)
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, "zhou"))
	update := store.UpdateRecordInput{Revision: item.Revision, Values: map[string]json.RawMessage{"labels": json.RawMessage(`["unknown"]`)}}
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, item.ID, update)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_field_option")
	update.Values["labels"] = json.RawMessage(`[]`)
	modified, err := updateRecordForTest(repo, ctx, admin, project.ID, item.ID, update)
	must(t, err)
	if string(modified.Values["contact"]) != `"zhou"` || string(modified.Values["labels"]) != `[]` {
		t.Fatalf("legacy update lost historical member field or empty array: %+v", modified.Values)
	}
}

func exercisePinnedMemberFieldProvenance(t *testing.T, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "固定表单类型边界")
	must(t, err)
	draft := nodeFlowConfiguration()
	draft.Fields = append(draft.Fields,
		store.ProjectField{ID: "old-staff", Key: "old-staff", Name: "人员编码", Kind: "member"},
		store.ProjectField{ID: "old-text", Key: "old-text", Name: "引用", Kind: "text"},
		store.ProjectField{ID: "old-choices", Key: "old-choices", Name: "候选", Kind: "multi_select", Options: []store.Option{{ID: "outside", Label: "Outside"}}})
	formFields := []store.ProjectFormField{{FieldID: "old-staff", Required: true}, {FieldID: "old-text"}, {FieldID: "old-choices"}}
	for _, field := range formFields {
		draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, store.ProjectFieldBinding{FieldID: field.FieldID})
	}
	draft.Types[0].WorkflowIDs = append(draft.Types[0].WorkflowIDs, "status-flow")
	draft.Forms[0].Fields = append(draft.Forms[0].Fields, formFields...)
	draft.Forms = append(draft.Forms, store.ProjectForm{ID: "status-form", Key: "status-form", Name: "状态表单", TypeID: "delivery", Context: "transition", Fields: formFields})
	draft.Workflows = append(draft.Workflows, store.ProjectWorkflow{ID: "status-flow", Key: "status-flow", Name: "状态流转", InitialStatusID: "pending",
		Statuses:    []store.WorkflowStatus{{ID: "pending", Name: "待处理", Category: "todo"}, {ID: "passed", Name: "已通过", Category: "done"}},
		Transitions: []store.ProjectWorkflowTransition{{From: "pending", To: "passed", FormID: "status-form"}}})
	first := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "固定表单兼容", SpaceID: space.ID}, first.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, "zhou", "editor")
	must(t, err)
	create := func(workflow string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: workflow, WorkflowID: workflow,
			RoleAssignments: map[string][]string{"lead": {admin.MemberID}}}, "")
		must(t, err)
		return record
	}
	node, status, retired := create("delivery-flow"), create("status-flow"), create("delivery-flow")
	draft, err = definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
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
	second := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	adopted, err := publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, 1, second.Revision)
	must(t, err)
	for _, record := range []*store.Record{&node, &status, &retired} {
		*record, err = updateRecordForTest(repo, ctx, admin, project.ID, record.ID, store.UpdateRecordInput{Revision: record.Revision,
			Values: map[string]json.RawMessage{"old-staff": json.RawMessage(`"outside"`)}})
		must(t, err)
	}
	for _, record := range []store.Record{node, status} {
		t.Run(record.WorkflowID, func(t *testing.T) {
			values := map[string]json.RawMessage{}
			invoke := func() error {
				if record.HasNodeFlow {
					values["extended"] = json.RawMessage(`true`)
					_, err := repo.ActOnRecordNode(t.Context(), admin, project.ID, record.ID, "intake",
						store.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo, admin, project.ID, record.ID, "intake"), Attempt: 1, Action: "confirm", Values: values})
					return err
				}
				passed := "passed"
				_, err := updateRecordForTest(repo, t.Context(), admin, project.ID, record.ID,
					store.UpdateRecordInput{Revision: record.Revision, Status: &passed, TransitionValues: values})
				return err
			}
			requireDomainError(t, invoke(), http.StatusBadRequest, "invalid_member_reference")
			values["old-staff"] = json.RawMessage(`"outside"`)
			requireDomainError(t, invoke(), http.StatusBadRequest, "invalid_member_reference")
			values["old-staff"], values["old-text"], values["old-choices"] = json.RawMessage(`"zhou"`), json.RawMessage(`"outside"`), json.RawMessage(`["outside"]`)
			must(t, invoke())
			live, err := readWorkItemRecord(repo, t.Context(), admin, project.ID, record.ID)
			must(t, err)
			if live.Revision != record.Revision+1 || string(live.Values["old-staff"]) != `"outside"` || live.Values["old-text"] != nil || live.Values["old-choices"] != nil {
				t.Fatalf("a cross-kind form wrote live attributes: %+v", live.Values)
			}
			history, err := readWorkItemRecordHistory(repo, t.Context(), admin, project.ID, record.ID, store.RecordPageQuery{})
			must(t, err)
			for _, field := range []string{"old-staff", "old-text", "old-choices"} {
				if !slices.ContainsFunc(history.Items, func(event store.RecordHistoryEntry) bool {
					return slices.ContainsFunc(event.Changes, func(change store.RecordHistoryChange) bool {
						return change.FieldID == field && string(change.After) == string(values[field])
					})
				}) {
					t.Fatalf("missing historical form value for %s: %+v", field, history.Items)
				}
			}
		})
	}
	// The remaining old node form has no live field kind after unbinding.
	draft, err = definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	draft.Types[0].FieldBindings = slices.DeleteFunc(draft.Types[0].FieldBindings, func(binding store.ProjectFieldBinding) bool { return binding.FieldID == "old-staff" })
	for i := range draft.Forms {
		draft.Forms[i].Fields = slices.DeleteFunc(draft.Forms[i].Fields, func(field store.ProjectFormField) bool { return field.FieldID == "old-staff" })
	}
	third := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, adopted.Revision, third.Revision)
	must(t, err)
	_, err = repo.ActOnRecordNode(ctx, admin, project.ID, retired.ID, "intake", store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, admin, project.ID, retired.ID, "intake"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage(`true`)},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_member_reference")
}

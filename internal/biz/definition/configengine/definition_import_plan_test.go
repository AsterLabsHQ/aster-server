package configengine

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestPlanDefinitionImportResolvesConflictAndRewritesClosure(t *testing.T) {
	source := projectImportPlanFixture(t)
	fieldRef := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "evidence"}
	rollupRef := ProjectTemplateImportReference{Kind: projectDefinitionRollup, ID: "deliverable-count"}
	target := ProjectDefinition{Revision: 9,
		Fields: []ProjectField{{ID: fieldRef.ID, Key: "internal_due", Name: "截止日期", Kind: "date"}},
		Roles:  []ProjectRoleDefinition{{ID: "target-engineer", Key: "engineer", Name: "工程师", Multiple: true}},
	}
	beforeSource, _ := json.Marshal(source)
	beforeTarget, _ := json.Marshal(target)

	_, _, preview, err := planDefinitionImport(source, target, []ProjectTemplateImportReference{rollupRef}, nil)
	if err != nil {
		t.Fatal(err)
	}
	index := indexProjectImportPlanItems(preview)
	if item := index[fieldRef]; item.Action != "conflict" || item.ConflictReason != "id_in_use" || item.Selected {
		t.Fatalf("conflicting dependency was not disclosed: %+v", item)
	}
	roleRef := ProjectTemplateImportReference{Kind: projectDefinitionRole, ID: "engineer"}
	if item := index[roleRef]; item.Action != "reuse" || item.TargetID != "target-engineer" {
		t.Fatalf("equivalent role using another ID was not reused: %+v", item)
	}
	if len(preview) != 8 || !index[rollupRef].Selected || index[rollupRef].Action != "add" {
		t.Fatalf("unexpected closure for rollup: %+v", preview)
	}

	rename := ProjectTemplateImportRename{ProjectTemplateImportReference: fieldRef, TargetKey: "delivery_evidence", TargetName: "交付证据"}
	merged, imported, planned, err := planDefinitionImport(source, target, []ProjectTemplateImportReference{rollupRef}, []ProjectTemplateImportRename{rename})
	if err != nil {
		t.Fatal(err)
	}
	index = indexProjectImportPlanItems(planned)
	field := index[fieldRef]
	if field.Action != "add" || field.TargetID == field.ID || field.TargetKey != rename.TargetKey || field.TargetName != rename.TargetName {
		t.Fatalf("invalid rename: %+v", field)
	}
	for _, item := range planned {
		if item.Action == "conflict" || item.Dependencies == nil {
			t.Fatalf("invalid planned item: %+v", item)
		}
	}
	if len(merged.Fields) != 2 || len(imported.Fields) != 1 || len(merged.Roles) != 1 || len(imported.Roles) != 1 ||
		merged.Types[0].FieldBindings[0].FieldID != field.TargetID || merged.Types[0].RoleIDs[0] != "target-engineer" ||
		merged.Forms[0].Fields[0].FieldID != field.TargetID || merged.Workflows[0].Transitions[0].RoleIDs[0] != "target-engineer" {
		t.Fatalf("refs were not rewritten: merged=%+v imported=%+v", merged, imported)
	}
	if err := validateProjectPublication(imported); err != nil {
		t.Fatalf("imported closure is not valid: %v", err)
	}
	duplicate, _, replay, err := planDefinitionImport(source, merged, []ProjectTemplateImportReference{rollupRef}, []ProjectTemplateImportRename{rename})
	if err != nil || !reflect.DeepEqual(duplicate, merged) {
		t.Fatalf("equivalent reimport changed the draft: %+v %v", duplicate, err)
	}
	for _, item := range replay {
		if item.Action != "reuse" {
			t.Fatalf("equivalent reimport failed to reuse a component: %+v", item)
		}
	}
	afterSource, _ := json.Marshal(source)
	afterTarget, _ := json.Marshal(target)
	if string(afterSource) != string(beforeSource) || string(afterTarget) != string(beforeTarget) {
		t.Fatal("planning changed the original source or target")
	}
}

func TestPlanDefinitionImportRewritesFormulaRollupReference(t *testing.T) {
	source := projectImportPlanFixture(t)
	fieldRef := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "computed"}
	rollupRef := ProjectTemplateImportReference{Kind: projectDefinitionRollup, ID: source.Rollups[0].ID}
	source.Fields = append(source.Fields, ProjectField{ID: fieldRef.ID, Key: fieldRef.ID, Name: "关联交付公式", Kind: "formula",
		Formula: &FormulaDefinition{ResultKind: "number", Expression: FormulaExpression{Op: "rollup", RollupID: rollupRef.ID}}})
	source.Types[0].FieldBindings = append(source.Types[0].FieldBindings, ProjectFieldBinding{FieldID: fieldRef.ID})
	rename := ProjectTemplateImportRename{ProjectTemplateImportReference: rollupRef, TargetName: "团队交付数量"}
	merged, _, preview, err := planDefinitionImport(source, ProjectDefinition{Revision: 1},
		[]ProjectTemplateImportReference{fieldRef}, []ProjectTemplateImportRename{rename})
	if err != nil {
		t.Fatal(err)
	}
	items := indexProjectImportPlanItems(preview)
	mapped := items[rollupRef]
	if mapped.Action != "add" || mapped.TargetID == "" || mapped.TargetID == rollupRef.ID ||
		len(merged.Rollups) != 1 || merged.Rollups[0].ID != mapped.TargetID {
		t.Fatalf("formula did not import its renamed rollup dependency: %+v", preview)
	}
	for _, field := range merged.Fields {
		if field.ID == fieldRef.ID && field.Formula.Expression.RollupID != mapped.TargetID {
			t.Fatalf("formula retained the old rollup reference: %+v", field.Formula)
		}
	}
	if source.Fields[len(source.Fields)-1].Formula.Expression.RollupID != rollupRef.ID {
		t.Fatal("dependency rewrite mutated the source template")
	}
	if err := validateProjectPublication(merged); err != nil {
		t.Fatalf("imported formula closure could not be published: %v", err)
	}
}

func TestPlanDefinitionImportPreventsAmbiguousSelectionAndSilentReplacement(t *testing.T) {
	source := projectImportPlanFixture(t)
	ref := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "evidence"}
	for _, test := range []struct {
		name, reason string
		target       ProjectField
	}{
		{"case insensitive ID", "id_in_use", ProjectField{ID: "EVIDENCE", Key: "deadline", Name: "截止日期", Kind: "date"}},
		{"case insensitive key", "key_in_use", ProjectField{ID: "target-evidence", Key: "EVIDENCE", Name: "截止日期", Kind: "date"}},
		{"same key with different definition", "key_in_use", ProjectField{ID: "target-evidence", Key: "evidence", Name: "验证证据", Kind: "date"}},
		{"same name", "name_in_use", ProjectField{ID: "target-evidence", Key: "deadline", Name: "验证证据", Kind: "date"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			target := ProjectDefinition{Revision: 4, Fields: []ProjectField{test.target}}
			target.InitializeLists()
			merged, _, preview, err := planDefinitionImport(source, target, []ProjectTemplateImportReference{ref}, nil)
			if err != nil || len(preview) != 1 || preview[0].Action != "conflict" || preview[0].ConflictReason != test.reason {
				t.Fatalf("expected %q conflict, got %+v %v", test.reason, preview, err)
			}
			if !reflect.DeepEqual(merged, target) {
				t.Fatalf("a conflict modified the target: %+v", merged)
			}
		})
	}
	for _, test := range []struct {
		name, code string
		refs       []ProjectTemplateImportReference
		renames    []ProjectTemplateImportRename
	}{
		{"empty selection", "invalid_project_template_import", nil, nil},
		{"duplicate selection", "invalid_project_template_import", []ProjectTemplateImportReference{ref, ref}, nil},
		{"unknown selection", "invalid_project_template_import", []ProjectTemplateImportReference{{Kind: projectDefinitionForm, ID: "missing"}}, nil},
		{"unrelated rename", "invalid_project_template_import_rename", []ProjectTemplateImportReference{ref},
			[]ProjectTemplateImportRename{{ProjectTemplateImportReference: ProjectTemplateImportReference{Kind: projectDefinitionRole, ID: "engineer"}, TargetKey: "eng2", TargetName: "新角色"}}},
		{"unkeyed relation rename with key", "invalid_project_template_import_rename", []ProjectTemplateImportReference{{Kind: projectDefinitionRelation, ID: "delivers"}},
			[]ProjectTemplateImportRename{{ProjectTemplateImportReference: ProjectTemplateImportReference{Kind: projectDefinitionRelation, ID: "delivers"}, TargetKey: "unavailable", TargetName: "新关系"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, _, _, err := planDefinitionImport(source, ProjectDefinition{Revision: 1}, test.refs, test.renames)
			var problem *Error
			if !errors.As(err, &problem) || problem.Code != test.code {
				t.Fatalf("expected %s, got %v", test.code, err)
			}
		})
	}
}

func TestPlanDefinitionImportRewritesDetailLayoutFieldIDs(t *testing.T) {
	source := projectImportPlanFixture(t)
	source.Workflows[0].Transitions[0].FormID = ""
	form := &source.Forms[0]
	form.Context = "detail"
	source.Types[0].DetailFormID = form.ID
	source.Types[0].CrossSpaceFields = []ProjectCrossSpaceFieldDefinition{{ID: "supplier-output", Name: "供应方交付物", Contexts: []string{"detail"}}}
	source.Types[1].FieldBindings = []ProjectFieldBinding{{FieldID: "evidence"}, {FieldID: "importance"}}
	deliveryFlow := ProjectWorkflow{ID: "delivery-flow", Key: "delivery_flow", Name: "交付审批",
		InitialStatusID: "todo", Statuses: source.Workflows[0].Statuses,
		Transitions: []ProjectWorkflowTransition{{From: "todo", To: "done"}}}
	source.Workflows = append(source.Workflows, deliveryFlow)
	source.Types[1].WorkflowIDs = []string{deliveryFlow.ID}
	source.Types[1].DefaultWorkflowID = deliveryFlow.ID
	source.Fields = append(source.Fields, ProjectField{ID: "importance", Key: "importance", Name: "重要度", Kind: "select",
		Options: []Option{{ID: "high", Label: "高"}}})
	view := ProjectDetailRelatedView{ID: "outputs", Name: "关联交付物",
		Sources: []ProjectDetailRelatedViewSource{
			{ID: "primary", Name: "本项目", RelationID: "delivers", Direction: "outbound",
				WorkflowIDs: []string{deliveryFlow.ID},
				Filter:      &RecordQueryFilter{All: []RecordQueryFilter{{FieldID: "importance", Operator: "eq", Value: json.RawMessage(`"high"`)}}}},
			{ID: "supplier", Name: "供应方项目", CrossSpaceFieldID: "supplier-output", WorkflowIDs: []string{deliveryFlow.ID}},
		},
		Columns: []ProjectRelatedViewColumn{{Kind: "title"}, {Kind: "field", ID: "evidence", Name: "证据", FieldKind: "text",
			Mappings: []ProjectRelatedViewColumnMapping{{SourceID: "primary", FieldID: "evidence"}, {SourceID: "supplier", FieldKey: "verification"}}}},
	}
	form.DetailLayout = &ProjectDetailLayout{Tabs: []ProjectDetailLayoutTab{{ID: "overview", Name: "概况", Groups: []ProjectDetailLayoutGroup{
		{ID: "evidence", Name: "证据", FieldIDs: []string{"evidence"}},
	}, RelatedViews: []ProjectDetailRelatedView{view}}}}
	fieldRef := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "evidence"}
	filterFieldRef := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "importance"}
	relationRef := ProjectTemplateImportReference{Kind: projectDefinitionRelation, ID: "delivers"}
	workflowRef := ProjectTemplateImportReference{Kind: projectDefinitionWorkflow, ID: deliveryFlow.ID}
	conflictingFlow := deliveryFlow
	conflictingFlow.Key, conflictingFlow.Name = "legacy_delivery", "既有交付流程"
	target := ProjectDefinition{Revision: 3,
		Fields: []ProjectField{{ID: "evidence", Key: "deadline", Name: "截止日期", Kind: "date"},
			{ID: "importance", Key: "effort", Name: "工作量", Kind: "number"}},
		Relations: []Relation{{ID: "delivers", Name: "既有关系", ReverseName: "反向", SourceTypeID: "external", TargetTypeID: "external"}},
		Types:     []ProjectWorkItemType{{ID: "external", Key: "external", Name: "外部事项"}},
		Workflows: []ProjectWorkflow{conflictingFlow},
	}
	_, imported, items, err := planDefinitionImport(source, target,
		[]ProjectTemplateImportReference{{Kind: projectDefinitionType, ID: source.Types[0].ID}},
		[]ProjectTemplateImportRename{{ProjectTemplateImportReference: fieldRef, TargetKey: "record_evidence", TargetName: "工作项证据"},
			{ProjectTemplateImportReference: relationRef, TargetName: "交付物关联"},
			{ProjectTemplateImportReference: workflowRef, TargetKey: "approval_delivery", TargetName: "交付审批流程"},
			{ProjectTemplateImportReference: filterFieldRef, TargetKey: "deliverable_importance", TargetName: "交付物重要度"}})
	if err != nil {
		t.Fatal(err)
	}
	field := indexProjectImportPlanItems(items)[fieldRef]
	if field.Action != "add" || field.TargetID == fieldRef.ID || len(imported.Forms) != 1 || imported.Forms[0].DetailLayout == nil {
		t.Fatalf("expected remapped form and field, got %+v / %+v", field, imported.Forms)
	}
	section := imported.Forms[0].DetailLayout.Tabs[0].Groups[0]
	if section.FieldIDs[0] != field.TargetID || imported.Forms[0].Fields[0].FieldID != field.TargetID ||
		form.DetailLayout.Tabs[0].Groups[0].FieldIDs[0] != fieldRef.ID || section.ID != "evidence" {
		t.Fatalf("field IDs were not safely remapped in the form and layout: %+v", section)
	}
	importedView := imported.Forms[0].DetailLayout.Tabs[0].RelatedViews[0]
	relation := indexProjectImportPlanItems(items)[relationRef]
	filterField := indexProjectImportPlanItems(items)[filterFieldRef]
	workflow := indexProjectImportPlanItems(items)[workflowRef]
	if importedView.Sources[0].RelationID != relation.TargetID || importedView.Sources[0].RelationID == relationRef.ID ||
		importedView.Columns[1].Mappings[0].FieldID != field.TargetID || view.Columns[1].Mappings[0].FieldID != fieldRef.ID {
		t.Fatalf("related view dependencies were not safely remapped: %+v (relation %+v)", importedView, relation)
	}
	filter := importedView.Sources[0].Filter
	if filterField.TargetID == filterFieldRef.ID || filter.All[0].FieldID != filterField.TargetID ||
		string(filter.All[0].Value) != `"high"` || view.Sources[0].Filter.All[0].FieldID != filterFieldRef.ID {
		t.Fatalf("related view filter references or scoped option values were not safely copied: %+v", filter)
	}
	if importedView.Sources[1].CrossSpaceFieldID != "supplier-output" || importedView.Columns[1].Mappings[1].FieldKey != "verification" {
		t.Fatalf("portable source or field key changed during import: %+v", importedView)
	}
	if workflow.TargetID == "" || workflow.TargetID == workflowRef.ID ||
		importedView.Sources[0].WorkflowIDs[0] != workflow.TargetID ||
		importedView.Sources[1].WorkflowIDs[0] != deliveryFlow.ID ||
		view.Sources[0].WorkflowIDs[0] != deliveryFlow.ID {
		t.Fatalf("expected to rewrite only the local workflow reference: %+v / %+v", importedView.Sources, workflow)
	}
	if err := validateProjectPublication(imported); err != nil {
		t.Fatalf("remapped layout failed publication validation: %v", err)
	}
}

func projectImportPlanFixture(t *testing.T) ProjectDefinition {
	t.Helper()
	source := ProjectDefinition{
		Revision: 2,
		Types: []ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", FieldBindings: []ProjectFieldBinding{{FieldID: "evidence", WriteRoleIDs: []string{"engineer"}}},
				RoleIDs: []string{"engineer"}, WorkflowIDs: []string{"regular"}, DefaultWorkflowID: "regular"},
			{ID: "deliverable", Key: "deliverable", Name: "交付物"},
			{ID: "unrelated", Key: "unrelated", Name: "不相关类型"},
		},
		Fields: []ProjectField{{ID: "evidence", Key: "evidence", Name: "验证证据", Kind: "text"}},
		Roles:  []ProjectRoleDefinition{{ID: "engineer", Key: "engineer", Name: "工程师", Multiple: true}},
		Workflows: []ProjectWorkflow{{ID: "regular", Key: "regular", Name: "交付流程", InitialStatusID: "todo",
			Statuses:    []WorkflowStatus{{ID: "todo", Name: "待处理", Category: "todo"}, {ID: "done", Name: "已完成", Category: "done"}},
			Transitions: []ProjectWorkflowTransition{{From: "todo", To: "done", RoleIDs: []string{"engineer"}, FormID: "verification"}}}},
		Forms: []ProjectForm{{ID: "verification", Key: "verification", Name: "验收表单", Context: "transition", TypeID: "request",
			Fields: []ProjectFormField{{FieldID: "evidence", Required: true}}}},
		Relations: []Relation{{ID: "delivers", Name: "交付物", ReverseName: "来源需求", SourceTypeID: "request", TargetTypeID: "deliverable"}},
		Rollups: []ProjectRollup{{ID: "deliverable-count", Name: "交付物数量", SourceTypeID: "request", Operation: "count",
			Path: []ProjectRollupHop{{RelationID: "delivers", Direction: "forward"}}}},
	}
	if err := normalizeProjectDefinition(&source); err != nil {
		t.Fatal(err)
	}
	if err := validateProjectPublication(source); err != nil {
		t.Fatal(err)
	}
	return source
}

func indexProjectImportPlanItems(items []ProjectTemplateImportItem) map[ProjectTemplateImportReference]ProjectTemplateImportItem {
	index := make(map[ProjectTemplateImportReference]ProjectTemplateImportItem, len(items))
	for _, item := range items {
		index[item.ProjectTemplateImportReference] = item
	}
	return index
}

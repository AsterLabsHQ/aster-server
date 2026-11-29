package store

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestPlanSpaceTemplateImportResolvesConflictAndRewritesClosure(t *testing.T) {
	source := spaceImportPlanFixture(t)
	fieldRef := SpaceDefinitionRef{Kind: spaceDefinitionField, ID: "evidence"}
	rollupRef := SpaceDefinitionRef{Kind: spaceDefinitionRollup, ID: "deliverable-count"}
	target := SpaceConfiguration{Revision: 9,
		Fields: []SpaceField{{ID: fieldRef.ID, Key: "internal_due", Name: "截止日期", Kind: "date"}},
		Roles:  []SpaceRole{{ID: "target-engineer", Key: "engineer", Name: "工程师", Multiple: true}},
	}
	beforeSource, _ := json.Marshal(source)
	beforeTarget, _ := json.Marshal(target)

	_, _, preview, err := planSpaceTemplateImport(source, target, []SpaceDefinitionRef{rollupRef}, nil)
	if err != nil {
		t.Fatal(err)
	}
	index := indexSpaceImportPlanItems(preview)
	if item := index[fieldRef]; item.Action != "conflict" || item.ConflictReason != "id_in_use" || item.Selected {
		t.Fatalf("conflicting dependency was not disclosed: %+v", item)
	}
	roleRef := SpaceDefinitionRef{Kind: spaceDefinitionRole, ID: "engineer"}
	if item := index[roleRef]; item.Action != "reuse" || item.TargetID != "target-engineer" {
		t.Fatalf("equivalent role using another ID was not reused: %+v", item)
	}
	if len(preview) != 8 || !index[rollupRef].Selected || index[rollupRef].Action != "add" {
		t.Fatalf("unexpected closure for rollup: %+v", preview)
	}

	rename := SpaceTemplateImportRename{SpaceDefinitionRef: fieldRef, TargetKey: "delivery_evidence", TargetName: "交付证据"}
	merged, imported, planned, err := planSpaceTemplateImport(source, target, []SpaceDefinitionRef{rollupRef}, []SpaceTemplateImportRename{rename})
	if err != nil {
		t.Fatal(err)
	}
	index = indexSpaceImportPlanItems(planned)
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
	if err := validateSpacePublication(imported); err != nil {
		t.Fatalf("imported closure is not valid: %v", err)
	}
	duplicate, _, replay, err := planSpaceTemplateImport(source, merged, []SpaceDefinitionRef{rollupRef}, []SpaceTemplateImportRename{rename})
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

func TestPlanSpaceTemplateImportRewritesFormulaRollupReference(t *testing.T) {
	source := spaceImportPlanFixture(t)
	fieldRef := SpaceDefinitionRef{Kind: spaceDefinitionField, ID: "computed"}
	rollupRef := SpaceDefinitionRef{Kind: spaceDefinitionRollup, ID: source.Rollups[0].ID}
	source.Fields = append(source.Fields, SpaceField{ID: fieldRef.ID, Key: fieldRef.ID, Name: "关联交付公式", Kind: "formula",
		Formula: &FormulaDefinition{ResultKind: "number", Expression: FormulaExpression{Op: "rollup", RollupID: rollupRef.ID}}})
	source.Types[0].FieldBindings = append(source.Types[0].FieldBindings, SpaceFieldBinding{FieldID: fieldRef.ID})
	rename := SpaceTemplateImportRename{SpaceDefinitionRef: rollupRef, TargetName: "团队交付数量"}
	merged, _, preview, err := planSpaceTemplateImport(source, SpaceConfiguration{Revision: 1},
		[]SpaceDefinitionRef{fieldRef}, []SpaceTemplateImportRename{rename})
	if err != nil {
		t.Fatal(err)
	}
	items := indexSpaceImportPlanItems(preview)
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
	if err := validateSpacePublication(merged); err != nil {
		t.Fatalf("imported formula closure could not be published: %v", err)
	}
}

func TestPlanSpaceTemplateImportPreventsAmbiguousSelectionAndSilentReplacement(t *testing.T) {
	source := spaceImportPlanFixture(t)
	ref := SpaceDefinitionRef{Kind: spaceDefinitionField, ID: "evidence"}
	for _, test := range []struct {
		name, reason string
		target       SpaceField
	}{
		{"case insensitive ID", "id_in_use", SpaceField{ID: "EVIDENCE", Key: "deadline", Name: "截止日期", Kind: "date"}},
		{"case insensitive key", "key_in_use", SpaceField{ID: "target-evidence", Key: "EVIDENCE", Name: "截止日期", Kind: "date"}},
		{"same key with different definition", "key_in_use", SpaceField{ID: "target-evidence", Key: "evidence", Name: "验证证据", Kind: "date"}},
		{"same name", "name_in_use", SpaceField{ID: "target-evidence", Key: "deadline", Name: "验证证据", Kind: "date"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			target := SpaceConfiguration{Revision: 4, Fields: []SpaceField{test.target}}
			merged, _, preview, err := planSpaceTemplateImport(source, target, []SpaceDefinitionRef{ref}, nil)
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
		refs       []SpaceDefinitionRef
		renames    []SpaceTemplateImportRename
	}{
		{"empty selection", "invalid_space_template_import", nil, nil},
		{"duplicate selection", "invalid_space_template_import", []SpaceDefinitionRef{ref, ref}, nil},
		{"unknown selection", "invalid_space_template_import", []SpaceDefinitionRef{{Kind: spaceDefinitionForm, ID: "missing"}}, nil},
		{"unrelated rename", "invalid_space_template_import_rename", []SpaceDefinitionRef{ref},
			[]SpaceTemplateImportRename{{SpaceDefinitionRef: SpaceDefinitionRef{Kind: spaceDefinitionRole, ID: "engineer"}, TargetKey: "eng2", TargetName: "新角色"}}},
		{"unkeyed relation rename with key", "invalid_space_template_import_rename", []SpaceDefinitionRef{{Kind: spaceDefinitionRelation, ID: "delivers"}},
			[]SpaceTemplateImportRename{{SpaceDefinitionRef: SpaceDefinitionRef{Kind: spaceDefinitionRelation, ID: "delivers"}, TargetKey: "unavailable", TargetName: "新关系"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, _, _, err := planSpaceTemplateImport(source, SpaceConfiguration{Revision: 1}, test.refs, test.renames)
			var problem *Error
			if !errors.As(err, &problem) || problem.Code != test.code {
				t.Fatalf("expected %s, got %v", test.code, err)
			}
		})
	}
}

func TestPlanSpaceTemplateImportRewritesDetailLayoutFieldIDs(t *testing.T) {
	source := spaceImportPlanFixture(t)
	source.Workflows[0].Transitions[0].FormID = ""
	form := &source.Forms[0]
	form.Context = "detail"
	source.Types[0].DetailFormID = form.ID
	source.Types[0].CrossSpaceFields = []SpaceCrossSpaceField{{ID: "supplier-output", Name: "供应方交付物", Contexts: []string{"detail"}}}
	source.Types[1].FieldBindings = []SpaceFieldBinding{{FieldID: "evidence"}, {FieldID: "importance"}}
	deliveryFlow := SpaceWorkflow{ID: "delivery-flow", Key: "delivery_flow", Name: "交付审批",
		InitialStatusID: "todo", Statuses: source.Workflows[0].Statuses,
		Transitions: []SpaceWorkflowTransition{{From: "todo", To: "done"}}}
	source.Workflows = append(source.Workflows, deliveryFlow)
	source.Types[1].WorkflowIDs = []string{deliveryFlow.ID}
	source.Types[1].DefaultWorkflowID = deliveryFlow.ID
	source.Fields = append(source.Fields, SpaceField{ID: "importance", Key: "importance", Name: "重要度", Kind: "select",
		Options: []Option{{ID: "high", Label: "高"}}})
	view := SpaceDetailRelatedView{ID: "outputs", Name: "关联交付物",
		Sources: []SpaceDetailRelatedViewSource{
			{ID: "primary", Name: "本项目", RelationID: "delivers", Direction: "outbound",
				WorkflowIDs: []string{deliveryFlow.ID},
				Filter:      &RecordQueryFilter{All: []RecordQueryFilter{{FieldID: "importance", Operator: "eq", Value: json.RawMessage(`"high"`)}}}},
			{ID: "supplier", Name: "供应方项目", CrossSpaceFieldID: "supplier-output", WorkflowIDs: []string{deliveryFlow.ID}},
		},
		Columns: []SpaceRelatedViewColumn{{Kind: "title"}, {Kind: "field", ID: "evidence", Name: "证据", FieldKind: "text",
			Mappings: []SpaceRelatedViewColumnMapping{{SourceID: "primary", FieldID: "evidence"}, {SourceID: "supplier", FieldKey: "verification"}}}},
	}
	form.DetailLayout = &SpaceDetailLayout{Tabs: []SpaceDetailTab{{ID: "overview", Name: "概况", Groups: []SpaceDetailGroup{
		{ID: "evidence", Name: "证据", FieldIDs: []string{"evidence"}},
	}, RelatedViews: []SpaceDetailRelatedView{view}}}}
	fieldRef := SpaceDefinitionRef{Kind: spaceDefinitionField, ID: "evidence"}
	filterFieldRef := SpaceDefinitionRef{Kind: spaceDefinitionField, ID: "importance"}
	relationRef := SpaceDefinitionRef{Kind: spaceDefinitionRelation, ID: "delivers"}
	workflowRef := SpaceDefinitionRef{Kind: spaceDefinitionWorkflow, ID: deliveryFlow.ID}
	conflictingFlow := deliveryFlow
	conflictingFlow.Key, conflictingFlow.Name = "legacy_delivery", "既有交付流程"
	target := SpaceConfiguration{Revision: 3,
		Fields: []SpaceField{{ID: "evidence", Key: "deadline", Name: "截止日期", Kind: "date"},
			{ID: "importance", Key: "effort", Name: "工作量", Kind: "number"}},
		Relations: []Relation{{ID: "delivers", Name: "既有关系", ReverseName: "反向", SourceTypeID: "external", TargetTypeID: "external"}},
		Types:     []SpaceType{{ID: "external", Key: "external", Name: "外部事项"}},
		Workflows: []SpaceWorkflow{conflictingFlow},
	}
	_, imported, items, err := planSpaceTemplateImport(source, target,
		[]SpaceDefinitionRef{{Kind: spaceDefinitionType, ID: source.Types[0].ID}},
		[]SpaceTemplateImportRename{{SpaceDefinitionRef: fieldRef, TargetKey: "record_evidence", TargetName: "工作项证据"},
			{SpaceDefinitionRef: relationRef, TargetName: "交付物关联"},
			{SpaceDefinitionRef: workflowRef, TargetKey: "approval_delivery", TargetName: "交付审批流程"},
			{SpaceDefinitionRef: filterFieldRef, TargetKey: "deliverable_importance", TargetName: "交付物重要度"}})
	if err != nil {
		t.Fatal(err)
	}
	field := indexSpaceImportPlanItems(items)[fieldRef]
	if field.Action != "add" || field.TargetID == fieldRef.ID || len(imported.Forms) != 1 || imported.Forms[0].DetailLayout == nil {
		t.Fatalf("expected remapped form and field, got %+v / %+v", field, imported.Forms)
	}
	section := imported.Forms[0].DetailLayout.Tabs[0].Groups[0]
	if section.FieldIDs[0] != field.TargetID || imported.Forms[0].Fields[0].FieldID != field.TargetID ||
		form.DetailLayout.Tabs[0].Groups[0].FieldIDs[0] != fieldRef.ID || section.ID != "evidence" {
		t.Fatalf("field IDs were not safely remapped in the form and layout: %+v", section)
	}
	importedView := imported.Forms[0].DetailLayout.Tabs[0].RelatedViews[0]
	relation := indexSpaceImportPlanItems(items)[relationRef]
	filterField := indexSpaceImportPlanItems(items)[filterFieldRef]
	workflow := indexSpaceImportPlanItems(items)[workflowRef]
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
	if err := validateSpacePublication(imported); err != nil {
		t.Fatalf("remapped layout failed publication validation: %v", err)
	}
}

func spaceImportPlanFixture(t *testing.T) SpaceConfiguration {
	t.Helper()
	source := SpaceConfiguration{
		Revision: 2,
		Types: []SpaceType{
			{ID: "request", Key: "request", Name: "需求", FieldBindings: []SpaceFieldBinding{{FieldID: "evidence", WriteRoleIDs: []string{"engineer"}}},
				RoleIDs: []string{"engineer"}, WorkflowIDs: []string{"regular"}, DefaultWorkflowID: "regular"},
			{ID: "deliverable", Key: "deliverable", Name: "交付物"},
			{ID: "unrelated", Key: "unrelated", Name: "不相关类型"},
		},
		Fields: []SpaceField{{ID: "evidence", Key: "evidence", Name: "验证证据", Kind: "text"}},
		Roles:  []SpaceRole{{ID: "engineer", Key: "engineer", Name: "工程师", Multiple: true}},
		Workflows: []SpaceWorkflow{{ID: "regular", Key: "regular", Name: "交付流程", InitialStatusID: "todo",
			Statuses:    []WorkflowStatus{{ID: "todo", Name: "待处理", Category: "todo"}, {ID: "done", Name: "已完成", Category: "done"}},
			Transitions: []SpaceWorkflowTransition{{From: "todo", To: "done", RoleIDs: []string{"engineer"}, FormID: "verification"}}}},
		Forms: []SpaceForm{{ID: "verification", Key: "verification", Name: "验收表单", Context: "transition", TypeID: "request",
			Fields: []SpaceFormField{{FieldID: "evidence", Required: true}}}},
		Relations: []Relation{{ID: "delivers", Name: "交付物", ReverseName: "来源需求", SourceTypeID: "request", TargetTypeID: "deliverable"}},
		Rollups: []SpaceRollup{{ID: "deliverable-count", Name: "交付物数量", SourceTypeID: "request", Operation: "count",
			Path: []SpaceRollupHop{{RelationID: "delivers", Direction: "forward"}}}},
	}
	if err := normalizeSpaceConfiguration(&source); err != nil {
		t.Fatal(err)
	}
	if err := validateSpacePublication(source); err != nil {
		t.Fatal(err)
	}
	return source
}

func indexSpaceImportPlanItems(items []SpaceTemplateImportItem) map[SpaceDefinitionRef]SpaceTemplateImportItem {
	index := make(map[SpaceDefinitionRef]SpaceTemplateImportItem, len(items))
	for _, item := range items {
		index[item.SpaceDefinitionRef] = item
	}
	return index
}

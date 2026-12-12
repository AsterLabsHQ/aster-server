package configengine

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
)

func TestTemplateTypeViewSourcePortability(t *testing.T) {
	source := projectImportPlanFixture(t)
	source.Relations, source.Rollups = nil, nil
	source.Workflows[0].Transitions[0].FormID = ""
	source.Types[0].DetailFormID = "verification"
	source.Types[0].CrossSpaceFields = []ProjectCrossSpaceFieldDefinition{{ID: "supplier-output", Name: "供应方交付物", Contexts: []string{"detail"}}}
	const anchorFieldID = "request-scope"
	source.Fields = append(source.Fields, ProjectField{ID: anchorFieldID, Key: anchorFieldID, Name: "需求范围", Kind: "text"})
	source.Types[0].FieldBindings = append(source.Types[0].FieldBindings, ProjectFieldBinding{FieldID: anchorFieldID})
	peerWorkflow := ProjectWorkflow{ID: "delivery-flow", Key: "delivery-flow", Name: "交付审核", InitialStatusID: "todo",
		Statuses: source.Workflows[0].Statuses, Transitions: []ProjectWorkflowTransition{{From: "todo", To: "done"}}}
	source.Workflows = append(source.Workflows, peerWorkflow)
	source.Types[1].FieldBindings = []ProjectFieldBinding{{FieldID: "evidence"}}
	source.Types[1].WorkflowIDs = []string{peerWorkflow.ID}
	source.Types[1].DefaultWorkflowID = peerWorkflow.ID
	source.AggregateFields = []ProjectAggregateField{{ID: "delivery-evidence", Key: "delivery-evidence", Name: "交付证据", FieldKind: "text",
		Mappings: []ProjectAggregateFieldMapping{
			{TypeID: "deliverable", FieldID: "evidence"},
			{AnchorTypeID: "request", CrossSpaceFieldID: "supplier-output", FieldKey: "evidence"},
		},
	}}
	form := &source.Forms[0]
	form.Context = "detail"
	form.DetailLayout = &ProjectDetailLayout{Tabs: []ProjectDetailLayoutTab{{ID: "overview", Name: "概况",
		Groups: []ProjectDetailLayoutGroup{{ID: "evidence", Name: "证据", FieldIDs: []string{"evidence"}}},
		RelatedViews: []ProjectDetailRelatedView{{ID: "outputs", Name: "交付物",
			Sources: []ProjectDetailRelatedViewSource{
				{ID: "local", Name: "本项目交付物", TypeID: "deliverable", WorkflowIDs: []string{peerWorkflow.ID},
					Filter: &RecordQueryFilter{Any: []RecordQueryFilter{
						{FieldID: "evidence", Operator: "eq", Value: json.RawMessage(`"已核验"`)},
						{FieldID: "evidence", Operator: "eq", AnchorFieldID: anchorFieldID},
					}}},
				{ID: "remote", Name: "供应方交付物", CrossSpaceFieldID: "supplier-output", WorkflowIDs: []string{peerWorkflow.ID},
					CrossSpaceFilter: &CrossSpaceRelatedViewFilter{Any: []CrossSpaceRelatedViewFilter{
						{FieldKey: "evidence", FieldKind: "text", Operator: "eq", Value: json.RawMessage(`"已核验"`)},
						{FieldKey: "evidence", FieldKind: "text", Operator: "eq", AnchorFieldID: anchorFieldID},
					}}},
			},
			Columns: []ProjectRelatedViewColumn{{Kind: "title"}, {Kind: "aggregate", AggregateFieldID: "delivery-evidence"}},
		}},
	}}}
	mustPlan(t, normalizeProjectDefinition(&source))
	mustPlan(t, validateProjectPublication(source))
	view := form.DetailLayout.Tabs[0].RelatedViews[0]
	if cloned := cloneProjectDetailLayout(form.DetailLayout); !reflect.DeepEqual(cloned.Tabs[0].RelatedViews[0], view) {
		t.Fatal("configuration clone dropped the type-only source or its portable counterpart")
	}

	formRef := ProjectTemplateImportReference{Kind: projectDefinitionForm, ID: form.ID}
	peer := ProjectTemplateImportReference{Kind: projectDefinitionType, ID: "deliverable"}
	field := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "evidence"}
	anchorField := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: anchorFieldID}
	workflow := ProjectTemplateImportReference{Kind: projectDefinitionWorkflow, ID: peerWorkflow.ID}
	broken := source
	broken.Types = slices.DeleteFunc(slices.Clone(source.Types), func(kind ProjectWorkItemType) bool { return kind.ID == peer.ID })
	_, _, _, err := planDefinitionImport(broken, ProjectDefinition{Revision: 1}, []ProjectTemplateImportReference{formRef}, nil)
	var problem *Error
	if !errors.As(err, &problem) || problem.Code != "invalid_project_template_import_dependency" {
		t.Fatalf("missing source type did not block import: %v", err)
	}

	target := ProjectDefinition{Revision: 3, Types: []ProjectWorkItemType{{ID: peer.ID, Key: "legacy-item", Name: "既有事项"}}}
	_, _, items, err := planDefinitionImport(source, target, []ProjectTemplateImportReference{formRef}, nil)
	mustPlan(t, err)
	byRef := indexProjectImportPlanItems(items)
	if item := byRef[peer]; item.Action != "conflict" || item.ConflictReason != "id_in_use" || item.Selected || !slices.Contains(byRef[formRef].Dependencies, peer) {
		t.Fatalf("source type must be a direct form dependency with an explicit collision: %+v", items)
	}

	merged, imported, items, err := planDefinitionImport(source, target, []ProjectTemplateImportReference{formRef}, []ProjectTemplateImportRename{
		{ProjectTemplateImportReference: peer, TargetKey: "delivery-material", TargetName: "交付材料"},
		{ProjectTemplateImportReference: field, TargetKey: "audited-evidence", TargetName: "核验证据"},
		{ProjectTemplateImportReference: anchorField, TargetKey: "scoped-request", TargetName: "关联需求范围"},
		{ProjectTemplateImportReference: workflow, TargetKey: "delivery-review", TargetName: "交付复核"},
	})
	mustPlan(t, err)
	byRef = indexProjectImportPlanItems(items)
	mappedAnchor := byRef[anchorField].TargetID
	if mappedAnchor == "" || mappedAnchor == anchorField.ID || !slices.Contains(byRef[formRef].Dependencies, anchorField) {
		t.Fatalf("current work item operand was not imported as a field dependency: %+v", byRef[formRef])
	}
	got := imported.Forms[0].DetailLayout.Tabs[0].RelatedViews[0]
	if local := got.Sources[0]; local.TypeID != byRef[peer].TargetID || local.TypeID == peer.ID || local.RelationID != "" ||
		!slices.Equal(local.WorkflowIDs, []string{byRef[workflow].TargetID}) ||
		local.Filter.Any[0].FieldID != byRef[field].TargetID || string(local.Filter.Any[0].Value) != `"已核验"` ||
		local.Filter.Any[1].FieldID != byRef[field].TargetID || local.Filter.Any[1].AnchorFieldID != mappedAnchor {
		t.Fatalf("type-only source references were not rewritten together: %+v", local)
	}
	wantPeer := view.Sources[1]
	wantPeer.CrossSpaceFilter = cloneCrossSpaceRelatedViewFilter(wantPeer.CrossSpaceFilter)
	wantPeer.CrossSpaceFilter.Any[1].AnchorFieldID = mappedAnchor
	if !reflect.DeepEqual(got.Sources[1], wantPeer) || view.Sources[0].TypeID != peer.ID ||
		view.Sources[0].Filter.Any[1].FieldID != field.ID || view.Sources[0].Filter.Any[1].AnchorFieldID != anchorField.ID ||
		view.Sources[1].CrossSpaceFilter.Any[1].AnchorFieldID != anchorField.ID {
		t.Fatal("selective import failed to isolate local operand remapping from portable references or mutated the original source")
	}
	mustPlan(t, validateProjectPublication(merged))
	resolved, err := resolveProjectRelatedViewAggregateColumns(got, "request", nil, projectAggregateFieldsByID(imported.AggregateFields))
	mustPlan(t, err)
	want := []ProjectRelatedViewColumnMapping{{SourceID: "local", FieldID: byRef[field].TargetID}, {SourceID: "remote", FieldKey: field.ID}}
	if !slices.Equal(resolved.Columns[1].Mappings, want) || got.Columns[1].Kind != "aggregate" {
		t.Fatalf("type-only view aggregate did not resolve the mapped field without modifying its definition: %+v", resolved.Columns[1])
	}
}

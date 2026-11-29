package store

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
)

func TestTemplateTypeViewSourcePortability(t *testing.T) {
	source := spaceImportPlanFixture(t)
	source.Relations, source.Rollups = nil, nil
	source.Workflows[0].Transitions[0].FormID = ""
	source.Types[0].DetailFormID = "verification"
	source.Types[0].CrossSpaceFields = []SpaceCrossSpaceField{{ID: "supplier-output", Name: "供应方交付物", Contexts: []string{"detail"}}}
	const anchorFieldID = "request-scope"
	source.Fields = append(source.Fields, SpaceField{ID: anchorFieldID, Key: anchorFieldID, Name: "需求范围", Kind: "text"})
	source.Types[0].FieldBindings = append(source.Types[0].FieldBindings, SpaceFieldBinding{FieldID: anchorFieldID})
	peerWorkflow := SpaceWorkflow{ID: "delivery-flow", Key: "delivery-flow", Name: "交付审核", InitialStatusID: "todo",
		Statuses: source.Workflows[0].Statuses, Transitions: []SpaceWorkflowTransition{{From: "todo", To: "done"}}}
	source.Workflows = append(source.Workflows, peerWorkflow)
	source.Types[1].FieldBindings = []SpaceFieldBinding{{FieldID: "evidence"}}
	source.Types[1].WorkflowIDs = []string{peerWorkflow.ID}
	source.Types[1].DefaultWorkflowID = peerWorkflow.ID
	source.AggregateFields = []SpaceAggregateField{{ID: "delivery-evidence", Key: "delivery-evidence", Name: "交付证据", FieldKind: "text",
		Mappings: []SpaceAggregateFieldMapping{
			{TypeID: "deliverable", FieldID: "evidence"},
			{AnchorTypeID: "request", CrossSpaceFieldID: "supplier-output", FieldKey: "evidence"},
		},
	}}
	form := &source.Forms[0]
	form.Context = "detail"
	form.DetailLayout = &SpaceDetailLayout{Tabs: []SpaceDetailTab{{ID: "overview", Name: "概况",
		Groups: []SpaceDetailGroup{{ID: "evidence", Name: "证据", FieldIDs: []string{"evidence"}}},
		RelatedViews: []SpaceDetailRelatedView{{ID: "outputs", Name: "交付物",
			Sources: []SpaceDetailRelatedViewSource{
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
			Columns: []SpaceRelatedViewColumn{{Kind: "title"}, {Kind: "aggregate", AggregateFieldID: "delivery-evidence"}},
		}},
	}}}
	mustSpaceTemplateSyncPlan(t, normalizeSpaceConfiguration(&source))
	mustSpaceTemplateSyncPlan(t, validateSpacePublication(source))
	view := form.DetailLayout.Tabs[0].RelatedViews[0]
	if cloned := form.DetailLayout.clone(); !reflect.DeepEqual(cloned.Tabs[0].RelatedViews[0], view) {
		t.Fatal("configuration clone dropped the type-only source or its portable counterpart")
	}

	formRef := SpaceDefinitionRef{Kind: spaceDefinitionForm, ID: form.ID}
	peer := SpaceDefinitionRef{Kind: spaceDefinitionType, ID: "deliverable"}
	field := SpaceDefinitionRef{Kind: spaceDefinitionField, ID: "evidence"}
	anchorField := SpaceDefinitionRef{Kind: spaceDefinitionField, ID: anchorFieldID}
	workflow := SpaceDefinitionRef{Kind: spaceDefinitionWorkflow, ID: peerWorkflow.ID}
	broken := source
	broken.Types = slices.DeleteFunc(slices.Clone(source.Types), func(kind SpaceType) bool { return kind.ID == peer.ID })
	_, _, _, err := planSpaceTemplateImport(broken, SpaceConfiguration{Revision: 1}, []SpaceDefinitionRef{formRef}, nil)
	var problem *Error
	if !errors.As(err, &problem) || problem.Code != "invalid_space_template_import_dependency" {
		t.Fatalf("missing source type did not block import: %v", err)
	}

	target := SpaceConfiguration{Revision: 3, Types: []SpaceType{{ID: peer.ID, Key: "legacy-item", Name: "既有事项"}}}
	_, _, items, err := planSpaceTemplateImport(source, target, []SpaceDefinitionRef{formRef}, nil)
	mustSpaceTemplateSyncPlan(t, err)
	byRef := indexSpaceImportPlanItems(items)
	if item := byRef[peer]; item.Action != "conflict" || item.ConflictReason != "id_in_use" || item.Selected || !slices.Contains(byRef[formRef].Dependencies, peer) {
		t.Fatalf("source type must be a direct form dependency with an explicit collision: %+v", items)
	}

	merged, imported, items, err := planSpaceTemplateImport(source, target, []SpaceDefinitionRef{formRef}, []SpaceTemplateImportRename{
		{SpaceDefinitionRef: peer, TargetKey: "delivery-material", TargetName: "交付材料"},
		{SpaceDefinitionRef: field, TargetKey: "audited-evidence", TargetName: "核验证据"},
		{SpaceDefinitionRef: anchorField, TargetKey: "scoped-request", TargetName: "关联需求范围"},
		{SpaceDefinitionRef: workflow, TargetKey: "delivery-review", TargetName: "交付复核"},
	})
	mustSpaceTemplateSyncPlan(t, err)
	byRef = indexSpaceImportPlanItems(items)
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
	mustSpaceTemplateSyncPlan(t, validateSpacePublication(merged))
	resolved, err := resolveSpaceRelatedViewAggregateColumns(got, "request", nil, spaceAggregateFieldsByID(imported.AggregateFields))
	mustSpaceTemplateSyncPlan(t, err)
	want := []SpaceRelatedViewColumnMapping{{SourceID: "local", FieldID: byRef[field].TargetID}, {SourceID: "remote", FieldKey: field.ID}}
	if !slices.Equal(resolved.Columns[1].Mappings, want) || got.Columns[1].Kind != "aggregate" {
		t.Fatalf("type-only view aggregate did not resolve the mapped field without modifying its definition: %+v", resolved.Columns[1])
	}
}

package store

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
)

func TestTemplateAggregateFieldPortability(t *testing.T) {
	source := projectImportPlanFixture(t)
	source.Workflows[0].Transitions[0].FormID = ""
	source.Types[0].DetailFormID = "verification"
	source.Types[0].CrossSpaceFields = []ProjectCrossSpaceFieldDefinition{{ID: "supplier-output", Name: "供应方交付物", Contexts: []string{"detail"}}}
	source.Types[1].FieldBindings = []ProjectFieldBinding{{FieldID: "evidence"}}
	source.Forms[0].Context = "detail"
	source.Forms[0].DetailLayout = &ProjectDetailLayout{Tabs: []ProjectDetailLayoutTab{{ID: "overview", Name: "概况",
		Groups: []ProjectDetailLayoutGroup{{ID: "evidence", Name: "证据", FieldIDs: []string{"evidence"}}}, RelatedViews: []ProjectDetailRelatedView{{
			ID: "outputs", Name: "关联交付物",
			Sources: []ProjectDetailRelatedViewSource{{ID: "local", Name: "本项目", RelationID: "delivers", Direction: "outbound"},
				{ID: "remote", Name: "供应方项目", CrossSpaceFieldID: "supplier-output"}},
			Columns: []ProjectRelatedViewColumn{{Kind: "title"}, {Kind: "aggregate", AggregateFieldID: "all-evidence"},
				{Kind: "field", ID: "evidence", Name: "单独证据", FieldKind: "text",
					Mappings: []ProjectRelatedViewColumnMapping{{SourceID: "local", FieldID: "evidence"}}}},
			DefaultOperations: &RecordRelatedViewOperations{SortColumnID: "all-evidence", GroupColumnID: "evidence",
				Filter: &RecordQueryFilter{All: []RecordQueryFilter{
					{FieldID: "all-evidence", Operator: "contains", Value: json.RawMessage(`"审核"`)},
					{FieldID: "evidence", Operator: "is_set"},
				}},
			},
		}}}}}
	source.AggregateFields = []ProjectAggregateField{{ID: "all-evidence", Key: "all-evidence", Name: "项目证据", FieldKind: "text",
		Mappings: []ProjectAggregateFieldMapping{{TypeID: "deliverable", FieldID: "evidence"},
			{AnchorTypeID: "request", CrossSpaceFieldID: "supplier-output", FieldKey: "verification"}},
	}}
	mustPlan(t, normalizeProjectDefinition(&source))
	mustPlan(t, validateProjectPublication(source))

	for _, test := range []struct {
		name, code string
		change     func(*RecordRelatedViewOperations)
	}{
		{"unknown referenced column", "invalid_related_view_column", func(defaults *RecordRelatedViewOperations) {
			defaults.GroupColumnID = "missing"
		}},
		{"aggregate operand does not match its resolved kind", "invalid_record_filter", func(defaults *RecordRelatedViewOperations) {
			defaults.Filter.All[0].Operator = "gte"
			defaults.Filter.All[0].Value = json.RawMessage(`5`)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			invalid := source
			invalid.Forms = slices.Clone(source.Forms)
			invalid.Forms[0].DetailLayout = cloneProjectDetailLayout(source.Forms[0].DetailLayout)
			test.change(invalid.Forms[0].DetailLayout.Tabs[0].RelatedViews[0].DefaultOperations)
			mustPlan(t, normalizeProjectDefinition(&invalid))
			var domain *Error
			if err := validateProjectPublication(invalid); !errors.As(err, &domain) || domain.Code != test.code {
				t.Fatalf("expected %s at publication, got %v", test.code, err)
			}
		})
	}

	form := ProjectTemplateImportReference{Kind: projectDefinitionForm, ID: "verification"}
	aggregate := ProjectTemplateImportReference{Kind: projectDefinitionAggregateField, ID: "all-evidence"}
	anchor := ProjectTemplateImportReference{Kind: projectDefinitionType, ID: "request"}
	peer := ProjectTemplateImportReference{Kind: projectDefinitionType, ID: "deliverable"}
	field := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "evidence"}
	renames := []ProjectTemplateImportRename{
		{ProjectTemplateImportReference: aggregate, TargetKey: "shared-evidence", TargetName: "共享证据"},
		{ProjectTemplateImportReference: anchor, TargetKey: "delivery-demand", TargetName: "交付需求"},
		{ProjectTemplateImportReference: peer, TargetKey: "delivery-material", TargetName: "交付材料"},
		{ProjectTemplateImportReference: field, TargetKey: "delivery-evidence", TargetName: "交付证据"},
	}
	target := ProjectDefinition{Revision: 1}
	merged, imported, items, err := planDefinitionImport(source, target, []ProjectTemplateImportReference{form}, renames)
	mustPlan(t, err)
	byRef := indexProjectImportPlanItems(items)
	if !slices.Contains(byRef[form].Dependencies, aggregate) || byRef[aggregate].Selected || byRef[aggregate].Action != "add" {
		t.Fatalf("form selection did not include its aggregate field: %+v", items)
	}
	for _, ref := range []ProjectTemplateImportReference{anchor, peer, field} {
		if !slices.Contains(byRef[aggregate].Dependencies, ref) || byRef[ref].Action != "add" || byRef[ref].TargetID == ref.ID {
			t.Fatalf("missing remapped aggregate dependency %v: %+v", ref, items)
		}
	}
	want := ProjectAggregateField{ID: byRef[aggregate].TargetID, Key: "shared-evidence", Name: "共享证据", FieldKind: "text",
		Mappings: []ProjectAggregateFieldMapping{{TypeID: byRef[peer].TargetID, FieldID: byRef[field].TargetID},
			{AnchorTypeID: byRef[anchor].TargetID, CrossSpaceFieldID: "supplier-output", FieldKey: "verification"}},
	}
	assertAggregate := func(config ProjectDefinition, want ProjectAggregateField) {
		t.Helper()
		if len(config.AggregateFields) != 1 || !reflect.DeepEqual(config.AggregateFields[0], want) || len(config.Forms) != 1 {
			t.Fatalf("unexpected imported aggregate/form: %+v / %+v; wanted %+v", config.AggregateFields, config.Forms, want)
		}
		view := config.Forms[0].DetailLayout.Tabs[0].RelatedViews[0]
		if view.Columns[1].AggregateFieldID != want.ID || view.Columns[2].ID != "evidence" ||
			view.Columns[2].Mappings[0].FieldID != want.Mappings[0].FieldID || view.Sources[1].CrossSpaceFieldID != "supplier-output" {
			t.Fatalf("aggregate field import changed form wiring: %+v", view)
		}
		defaults := view.DefaultOperations
		if defaults == nil || defaults.SortColumnID != want.ID || defaults.SortDirection != "asc" || defaults.GroupColumnID != "evidence" ||
			defaults.Filter == nil || len(defaults.Filter.All) != 2 || defaults.Filter.All[0].FieldID != want.ID ||
			string(defaults.Filter.All[0].Value) != `"审核"` || defaults.Filter.All[1].FieldID != "evidence" {
			t.Fatalf("view defaults did not preserve custom IDs and remap aggregate references: %+v", defaults)
		}
		mustPlan(t, validateProjectPublication(config))
	}
	assertAggregate(imported, want)
	originalView := source.Forms[0].DetailLayout.Tabs[0].RelatedViews[0]
	if source.AggregateFields[0].Mappings[0].FieldID != "evidence" || originalView.Columns[1].AggregateFieldID != aggregate.ID ||
		originalView.DefaultOperations.SortColumnID != aggregate.ID || originalView.DefaultOperations.Filter.All[0].FieldID != aggregate.ID {
		t.Fatal("import rewrote the source definition")
	}

	toTemplate := func(config ProjectDefinition) projectTemplateContents {
		return projectTemplateContents{definition: config, config: materializeProjectDefinition(config)}
	}
	projectTemplate, projectItems, err := planProjectTemplateImport(toTemplate(source), toTemplate(target), []ProjectTemplateImportReference{form}, renames)
	mustPlan(t, err)
	assertAggregate(projectTemplate.definition, want)
	assertAggregate(projectTemplateImportSubset(projectTemplate, projectItems).definition, want)
	snapshot, err := projectTemplate.snapshot()
	mustPlan(t, err)
	decoded, err := decodeProjectTemplateSnapshot(snapshot)
	mustPlan(t, err)
	assertAggregate(decoded.definition, want)
	if summary := summarizeTemplateConfiguration(decoded.config, &decoded.definition, 0); summary.AggregateFields != 1 {
		t.Fatalf("preview omitted aggregate fields: %+v", summary)
	}

	next := merged
	next.AggregateFields = slices.Clone(merged.AggregateFields)
	next.AggregateFields[0].Mappings = slices.Clone(merged.AggregateFields[0].Mappings)
	next.AggregateFields[0].Mappings[1].FieldKey = "verified_evidence"
	want.Mappings[1].FieldKey = "verified_evidence"
	assertAggregate(next, want)
	changes, err := compareProjectDefinitionHistory(merged, next)
	mustPlan(t, err)
	if len(changes) != 1 || changes[0].Kind != "aggregate_field" || changes[0].ID != want.ID || changes[0].Action != "updated" {
		t.Fatalf("aggregate change missing from release history: %+v", changes)
	}
	var prior, changed ProjectAggregateField
	mustPlan(t, json.Unmarshal(changes[0].Before, &prior))
	mustPlan(t, json.Unmarshal(changes[0].After, &changed))
	if prior.Mappings[1].FieldKey != "verification" || !reflect.DeepEqual(changed, want) {
		t.Fatalf("invalid release history snapshots: before=%+v after=%+v", prior, changed)
	}
}

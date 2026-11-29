package store

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
)

func TestTemplateAggregateFieldPortability(t *testing.T) {
	source := spaceImportPlanFixture(t)
	source.Workflows[0].Transitions[0].FormID = ""
	source.Types[0].DetailFormID = "verification"
	source.Types[0].CrossSpaceFields = []SpaceCrossSpaceField{{ID: "supplier-output", Name: "供应方交付物", Contexts: []string{"detail"}}}
	source.Types[1].FieldBindings = []SpaceFieldBinding{{FieldID: "evidence"}}
	source.Forms[0].Context = "detail"
	source.Forms[0].DetailLayout = &SpaceDetailLayout{Tabs: []SpaceDetailTab{{ID: "overview", Name: "概况",
		Groups: []SpaceDetailGroup{{ID: "evidence", Name: "证据", FieldIDs: []string{"evidence"}}}, RelatedViews: []SpaceDetailRelatedView{{
			ID: "outputs", Name: "关联交付物",
			Sources: []SpaceDetailRelatedViewSource{{ID: "local", Name: "本项目", RelationID: "delivers", Direction: "outbound"},
				{ID: "remote", Name: "供应方项目", CrossSpaceFieldID: "supplier-output"}},
			Columns: []SpaceRelatedViewColumn{{Kind: "title"}, {Kind: "aggregate", AggregateFieldID: "all-evidence"},
				{Kind: "field", ID: "evidence", Name: "单独证据", FieldKind: "text",
					Mappings: []SpaceRelatedViewColumnMapping{{SourceID: "local", FieldID: "evidence"}}}},
			DefaultOperations: &RecordRelatedViewOperations{SortColumnID: "all-evidence", GroupColumnID: "evidence",
				Filter: &RecordQueryFilter{All: []RecordQueryFilter{
					{FieldID: "all-evidence", Operator: "contains", Value: json.RawMessage(`"审核"`)},
					{FieldID: "evidence", Operator: "is_set"},
				}},
			},
		}}}}}
	source.AggregateFields = []SpaceAggregateField{{ID: "all-evidence", Key: "all-evidence", Name: "项目证据", FieldKind: "text",
		Mappings: []SpaceAggregateFieldMapping{{TypeID: "deliverable", FieldID: "evidence"},
			{AnchorTypeID: "request", CrossSpaceFieldID: "supplier-output", FieldKey: "verification"}},
	}}
	mustSpaceTemplateSyncPlan(t, normalizeSpaceConfiguration(&source))
	mustSpaceTemplateSyncPlan(t, validateSpacePublication(source))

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
			invalid.Forms[0].DetailLayout = source.Forms[0].DetailLayout.clone()
			test.change(invalid.Forms[0].DetailLayout.Tabs[0].RelatedViews[0].DefaultOperations)
			mustSpaceTemplateSyncPlan(t, normalizeSpaceConfiguration(&invalid))
			var domain *Error
			if err := validateSpacePublication(invalid); !errors.As(err, &domain) || domain.Code != test.code {
				t.Fatalf("expected %s at publication, got %v", test.code, err)
			}
		})
	}

	form := SpaceDefinitionRef{Kind: spaceDefinitionForm, ID: "verification"}
	aggregate := SpaceDefinitionRef{Kind: spaceDefinitionAggregateField, ID: "all-evidence"}
	anchor := SpaceDefinitionRef{Kind: spaceDefinitionType, ID: "request"}
	peer := SpaceDefinitionRef{Kind: spaceDefinitionType, ID: "deliverable"}
	field := SpaceDefinitionRef{Kind: spaceDefinitionField, ID: "evidence"}
	renames := []SpaceTemplateImportRename{
		{SpaceDefinitionRef: aggregate, TargetKey: "shared-evidence", TargetName: "共享证据"},
		{SpaceDefinitionRef: anchor, TargetKey: "delivery-demand", TargetName: "交付需求"},
		{SpaceDefinitionRef: peer, TargetKey: "delivery-material", TargetName: "交付材料"},
		{SpaceDefinitionRef: field, TargetKey: "delivery-evidence", TargetName: "交付证据"},
	}
	target := SpaceConfiguration{Revision: 1}
	merged, imported, items, err := planSpaceTemplateImport(source, target, []SpaceDefinitionRef{form}, renames)
	mustSpaceTemplateSyncPlan(t, err)
	byRef := indexSpaceImportPlanItems(items)
	if !slices.Contains(byRef[form].Dependencies, aggregate) || byRef[aggregate].Selected || byRef[aggregate].Action != "add" {
		t.Fatalf("form selection did not include its aggregate field: %+v", items)
	}
	for _, ref := range []SpaceDefinitionRef{anchor, peer, field} {
		if !slices.Contains(byRef[aggregate].Dependencies, ref) || byRef[ref].Action != "add" || byRef[ref].TargetID == ref.ID {
			t.Fatalf("missing remapped aggregate dependency %v: %+v", ref, items)
		}
	}
	want := SpaceAggregateField{ID: byRef[aggregate].TargetID, Key: "shared-evidence", Name: "共享证据", FieldKind: "text",
		Mappings: []SpaceAggregateFieldMapping{{TypeID: byRef[peer].TargetID, FieldID: byRef[field].TargetID},
			{AnchorTypeID: byRef[anchor].TargetID, CrossSpaceFieldID: "supplier-output", FieldKey: "verification"}},
	}
	assertAggregate := func(config SpaceConfiguration, want SpaceAggregateField) {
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
		mustSpaceTemplateSyncPlan(t, validateSpacePublication(config))
	}
	assertAggregate(imported, want)
	originalView := source.Forms[0].DetailLayout.Tabs[0].RelatedViews[0]
	if source.AggregateFields[0].Mappings[0].FieldID != "evidence" || originalView.Columns[1].AggregateFieldID != aggregate.ID ||
		originalView.DefaultOperations.SortColumnID != aggregate.ID || originalView.DefaultOperations.Filter.All[0].FieldID != aggregate.ID {
		t.Fatal("import rewrote the source definition")
	}

	toTemplate := func(config SpaceConfiguration) projectTemplateContents {
		release := &SpaceRelease{Configuration: config}
		return projectTemplateContents{release: release, config: materializeProjectRelease(*release), independent: true}
	}
	projectTemplate, projectItems, err := planProjectTemplateImport(toTemplate(source), toTemplate(target), []SpaceDefinitionRef{form}, renames)
	mustSpaceTemplateSyncPlan(t, err)
	assertAggregate(projectTemplate.release.Configuration, want)
	assertAggregate(projectTemplateImportSubset(projectTemplate, projectItems).release.Configuration, want)
	snapshot, err := projectTemplate.snapshot()
	mustSpaceTemplateSyncPlan(t, err)
	decoded, err := decodeProjectTemplateSnapshot(t.Context(), nil, "tenant", "space", 0, snapshot)
	mustSpaceTemplateSyncPlan(t, err)
	assertAggregate(decoded.release.Configuration, want)
	if summary := summarizeTemplateConfiguration(decoded.config, &decoded.release.Configuration, 0); summary.AggregateFields != 1 {
		t.Fatalf("preview omitted aggregate fields: %+v", summary)
	}

	mappings, claims := syncPlanTestInitialState(t, items, renames...)
	source.AggregateFields[0].Mappings[1].FieldKey = "verified_evidence"
	next, synced, _, _, err := planSpaceTemplateSync(source, merged, []SpaceDefinitionRef{form}, mappings, claims, nil)
	mustSpaceTemplateSyncPlan(t, err)
	want.Mappings[1].FieldKey = "verified_evidence"
	assertAggregate(next, want)
	assertAggregate(synced, want)
	changes, err := compareProjectDefinitionHistory(merged, next)
	mustSpaceTemplateSyncPlan(t, err)
	if len(changes) != 1 || changes[0].Kind != "aggregate_field" || changes[0].ID != want.ID || changes[0].Action != "updated" {
		t.Fatalf("aggregate change missing from release history: %+v", changes)
	}
	var prior, changed SpaceAggregateField
	mustSpaceTemplateSyncPlan(t, json.Unmarshal(changes[0].Before, &prior))
	mustSpaceTemplateSyncPlan(t, json.Unmarshal(changes[0].After, &changed))
	if prior.Mappings[1].FieldKey != "verification" || !reflect.DeepEqual(changed, want) {
		t.Fatalf("invalid release history snapshots: before=%+v after=%+v", prior, changed)
	}
}

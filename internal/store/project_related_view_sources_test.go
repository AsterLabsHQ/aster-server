package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestProjectRelatedViewSourcesValidateFieldMappings(t *testing.T) {
	for _, test := range []struct {
		name, code string
		change     func(*ProjectDetailRelatedView)
	}{
		{name: "mixed sources"},
		{name: "duplicate source", code: "invalid_project_related_view_sources", change: func(view *ProjectDetailRelatedView) {
			view.Sources[1].ID = view.Sources[0].ID
		}},
		{name: "cross-space filter", code: "invalid_project_related_view_sources", change: func(view *ProjectDetailRelatedView) {
			view.Sources[1].Filter = &RecordQueryFilter{FieldID: "rating", Operator: "is_set"}
		}},
		{name: "duplicate workflow", code: "invalid_project_related_view_workflows", change: func(view *ProjectDetailRelatedView) {
			view.Sources[0].WorkflowIDs = []string{"review", "review"}
		}},
		{name: "unbound workflow", code: "invalid_project_related_view_workflows", change: func(view *ProjectDetailRelatedView) {
			view.Sources[0].WorkflowIDs = []string{"non-counterpart-flow"}
		}},
		{name: "reserved column ID", code: "invalid_project_related_view_columns", change: func(view *ProjectDetailRelatedView) {
			view.Columns[1].ID = "title"
		}},
		{name: "nonexistent mapping source", code: "invalid_project_related_view_column_mapping", change: func(view *ProjectDetailRelatedView) {
			view.Columns[1].Mappings[1].SourceID = "missing"
		}},
		{name: "nonportable cross-space mapping", code: "invalid_project_related_view_column_mapping", change: func(view *ProjectDetailRelatedView) {
			view.Columns[1].Mappings[1] = ProjectRelatedViewColumnMapping{SourceID: "supplier", FieldID: "rating"}
		}},
		{name: "wrong counterpart kind", code: "invalid_project_related_view_column_field", change: func(view *ProjectDetailRelatedView) {
			view.Columns[1].FieldKind = "text"
		}},
		{name: "wrong direction", code: "invalid_project_related_view_relation", change: func(view *ProjectDetailRelatedView) {
			view.Sources[0].Direction = recordLinkInbound
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			view := ProjectDetailRelatedView{ID: "outputs", Name: "交付物",
				Sources: []ProjectDetailRelatedViewSource{
					{ID: "primary", Name: " 本地交付物 ", RelationID: "outputs", Direction: recordLinkOutbound,
						WorkflowIDs: []string{"review", "acceptance"}, Filter: &RecordQueryFilter{FieldID: "rating", Operator: "is_set"}},
					{ID: "supplier", Name: "供应方项目", CrossSpaceFieldID: "supplier-artifact", WorkflowIDs: []string{"supplier-review"}},
				},
				Columns: []ProjectRelatedViewColumn{{Kind: "title"}, {Kind: "field", ID: "review-rating", Name: " 评级 ", FieldKind: "number",
					Mappings: []ProjectRelatedViewColumnMapping{{SourceID: "primary", FieldID: "rating"}, {SourceID: "supplier", FieldKey: "review-rating"}}}},
			}
			anchor := ProjectWorkItemType{ID: "order", CrossSpaceFields: []ProjectCrossSpaceFieldDefinition{{ID: "supplier-artifact", Contexts: []string{"detail"}}}}
			types := map[string]ProjectWorkItemType{"output": {ID: "output", WorkflowIDs: []string{"review", "acceptance"}}}
			relations := map[string]Relation{"outputs": {ID: "outputs", SourceTypeID: "order", TargetTypeID: "output"}}
			bound := map[string]map[string]bool{"output": {"rating": true}}
			fields := map[string]ProjectField{"rating": {ID: "rating", Kind: "number"}}
			if test.change != nil {
				test.change(&view)
			}
			err := normalizeProjectRelatedView(&view, nil)
			if err == nil {
				err = validateProjectRelatedView(view, anchor, types, relations, bound, fields)
			}
			if test.code != "" {
				var domain *Error
				if !errors.As(err, &domain) || domain.Code != test.code {
					t.Fatalf("expected %s, got %v", test.code, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			projected := projectDetailRelatedViews([]ProjectDetailRelatedView{view}, "", nil)[0]
			raw, err := json.Marshal(projected)
			if err != nil {
				t.Fatal(err)
			}
			if len(projected.Sources) != 2 || projected.Sources[0].Name != "本地交付物" ||
				bytes.Contains(raw, []byte(`"filter"`)) || bytes.Contains(raw, []byte(`"workflowIds"`)) ||
				len(projected.Columns) != 1 || view.Columns[1].Name != "评级" || view.Sources[0].Filter == nil ||
				!slices.Equal(view.Sources[0].WorkflowIDs, []string{"acceptance", "review"}) {
				t.Fatalf("expected a trimmed and independently projected layout, got %+v", projected)
			}
		})
	}
}

func TestProjectRelatedViewTypeSourcePublication(t *testing.T) {
	for _, test := range []struct {
		name, code string
		change     func(*ProjectDetailRelatedView)
	}{
		{name: "typed source"},
		{name: "typed source without conditions", change: func(view *ProjectDetailRelatedView) {
			view.Sources[0].Filter = nil
			view.Sources[0].WorkflowIDs = nil
		}},
		{name: "malformed id", code: "invalid_project_related_view_sources", change: func(view *ProjectDetailRelatedView) {
			view.Sources[0].TypeID = "invalid type"
		}},
		{name: "unpublished type", code: "invalid_project_related_view_type", change: func(view *ProjectDetailRelatedView) {
			view.Sources[0].TypeID = "other"
		}},
		{name: "relation conflict", code: "invalid_project_related_view_sources", change: func(view *ProjectDetailRelatedView) {
			view.Sources[0].RelationID, view.Sources[0].Direction = "delivery", recordLinkOutbound
		}},
		{name: "cross-slot conflict", code: "invalid_project_related_view_sources", change: func(view *ProjectDetailRelatedView) {
			view.Sources[0].CrossSpaceFieldID = "delivery"
		}},
		{name: "cross-filter conflict", code: "invalid_project_related_view_sources", change: func(view *ProjectDetailRelatedView) {
			view.Sources[0].CrossSpaceFilter = &CrossSpaceRelatedViewFilter{FieldKey: "evidence", FieldKind: "text", Operator: "is_set"}
		}},
		{name: "wrong workflow", code: "invalid_project_related_view_workflows", change: func(view *ProjectDetailRelatedView) {
			view.Sources[0].WorkflowIDs = []string{"request"}
		}},
		{name: "wrong filter field", code: "invalid_project_related_view_filter_field", change: func(view *ProjectDetailRelatedView) {
			view.Sources[0].Filter.FieldID = "scope"
		}},
		{name: "wrong field mapping", code: "invalid_project_related_view_column_field", change: func(view *ProjectDetailRelatedView) {
			view.Columns[1].Mappings[0].FieldID = "scope"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			anchor := ProjectWorkItemType{ID: "request", WorkflowIDs: []string{"request"}}
			types := map[string]ProjectWorkItemType{"request": anchor, "deliverable": {ID: "deliverable", WorkflowIDs: []string{"review"}}}
			bound := map[string]map[string]bool{"request": {"scope": true}, "deliverable": {"evidence": true}}
			fields := map[string]ProjectField{"scope": {ID: "scope", Kind: "text"}, "evidence": {ID: "evidence", Kind: "text"}}
			view := ProjectDetailRelatedView{ID: "published-results", Name: "交付记录",
				Sources: []ProjectDetailRelatedViewSource{{ID: "all-deliverables", Name: "交付物", TypeID: "deliverable",
					WorkflowIDs: []string{"review"}, Filter: &RecordQueryFilter{FieldID: "evidence", Operator: "is_set"}}},
				Columns: []ProjectRelatedViewColumn{{Kind: "title"}, {Kind: "field", FieldKind: "text", ID: "evidence", Name: "证据",
					Mappings: []ProjectRelatedViewColumnMapping{{SourceID: "all-deliverables", FieldID: "evidence"}}}},
			}
			if test.change != nil {
				test.change(&view)
			}
			err := normalizeProjectRelatedView(&view, nil)
			if err == nil {
				err = validateProjectRelatedView(view, anchor, types, nil, bound, fields)
			}
			if test.code != "" {
				var domain *Error
				if !errors.As(err, &domain) || domain.Code != test.code {
					t.Fatalf("expected %s, got %v", test.code, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			source := projectDetailRelatedViews([]ProjectDetailRelatedView{view}, "", nil)[0].Sources[0]
			raw, err := json.Marshal(source)
			if err != nil {
				t.Fatal(err)
			}
			if !source.ReadOnly || bytes.Contains(raw, []byte(`"typeId"`)) ||
				bytes.Contains(raw, []byte(`"filter"`)) || bytes.Contains(raw, []byte(`"workflowIds"`)) {
				t.Fatalf("detail form should advertise a read-only source and omit its definition: %s", raw)
			}
		})
	}
}

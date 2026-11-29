package store

import (
	"errors"
	"testing"
)

func TestSpaceRelatedViewSourcesValidateFieldMappings(t *testing.T) {
	for _, test := range []struct {
		name, code string
		change     func(*SpaceDetailRelatedView)
	}{
		{name: "mixed sources"},
		{name: "duplicate source", code: "invalid_space_related_view_sources", change: func(view *SpaceDetailRelatedView) {
			view.Sources[1].ID = view.Sources[0].ID
		}},
		{name: "cross-space filter", code: "invalid_space_related_view_sources", change: func(view *SpaceDetailRelatedView) {
			view.Sources[1].Filter = &RecordQueryFilter{FieldID: "rating", Operator: "is_set"}
		}},
		{name: "reserved column ID", code: "invalid_space_related_view_columns", change: func(view *SpaceDetailRelatedView) {
			view.Columns[1].ID = "title"
		}},
		{name: "nonexistent mapping source", code: "invalid_space_related_view_column_mapping", change: func(view *SpaceDetailRelatedView) {
			view.Columns[1].Mappings[1].SourceID = "missing"
		}},
		{name: "nonportable cross-space mapping", code: "invalid_space_related_view_column_mapping", change: func(view *SpaceDetailRelatedView) {
			view.Columns[1].Mappings[1] = SpaceRelatedViewColumnMapping{SourceID: "supplier", FieldID: "rating"}
		}},
		{name: "wrong counterpart kind", code: "invalid_space_related_view_column_field", change: func(view *SpaceDetailRelatedView) {
			view.Columns[1].FieldKind = "text"
		}},
		{name: "wrong direction", code: "invalid_space_related_view_relation", change: func(view *SpaceDetailRelatedView) {
			view.Sources[0].Direction = recordLinkInbound
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			view := SpaceDetailRelatedView{ID: "outputs", Name: "交付物",
				Sources: []SpaceDetailRelatedViewSource{
					{ID: "primary", Name: " 本地交付物 ", RelationID: "outputs", Direction: recordLinkOutbound,
						Filter: &RecordQueryFilter{FieldID: "rating", Operator: "is_set"}},
					{ID: "supplier", Name: "供应方项目", CrossSpaceFieldID: "supplier-artifact"},
				},
				Columns: []SpaceRelatedViewColumn{{Kind: "title"}, {Kind: "field", ID: "review-rating", Name: " 评级 ", FieldKind: "number",
					Mappings: []SpaceRelatedViewColumnMapping{{SourceID: "primary", FieldID: "rating"}, {SourceID: "supplier", FieldKey: "review-rating"}}}},
			}
			anchor := SpaceType{ID: "order", CrossSpaceFields: []SpaceCrossSpaceField{{ID: "supplier-artifact", Contexts: []string{"detail"}}}}
			relations := map[string]Relation{"outputs": {ID: "outputs", SourceTypeID: "order", TargetTypeID: "output"}}
			bound := map[string]map[string]bool{"output": {"rating": true}}
			fields := map[string]SpaceField{"rating": {ID: "rating", Kind: "number"}}
			if test.change != nil {
				test.change(&view)
			}
			err := normalizeSpaceRelatedView(&view, nil)
			if err == nil {
				err = validateSpaceRelatedView(view, anchor, relations, bound, fields)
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
			projected := projectDetailRelatedViews([]SpaceDetailRelatedView{view})[0]
			if len(projected.Sources) != 2 || projected.Sources[0].Name != "本地交付物" || projected.Sources[0].Filter != nil ||
				len(projected.Columns) != 1 || view.Columns[1].Name != "评级" || view.Sources[0].Filter == nil {
				t.Fatalf("expected a trimmed and independently projected layout, got %+v", projected)
			}
		})
	}
}

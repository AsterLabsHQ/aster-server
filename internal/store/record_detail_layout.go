package store

type RecordDetailLayout struct {
	Tabs []RecordDetailTab `json:"tabs"`
}

type RecordDetailTab struct {
	ID           string                     `json:"id"`
	Name         string                     `json:"name"`
	Groups       []ProjectDetailLayoutGroup `json:"groups"`
	RelatedViews []RecordDetailRelatedView  `json:"relatedViews,omitempty"`
}

type RecordDetailRelatedView struct {
	ID      string                          `json:"id"`
	Name    string                          `json:"name"`
	Mode    string                          `json:"mode,omitempty"`
	Sources []RecordDetailRelatedViewSource `json:"sources"`
	Columns []RecordDetailRelatedViewColumn `json:"columns"`
}

type RecordDetailRelatedViewSource struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	RelationID        string `json:"relationId,omitempty"`
	Direction         string `json:"direction,omitempty"`
	CrossSpaceFieldID string `json:"crossSpaceFieldId,omitempty"`
	ReadOnly          bool   `json:"readOnly,omitempty"`
}

type RecordDetailRelatedViewColumn struct {
	Kind string `json:"kind"`
}

func projectRecordDetailLayout(layout *ProjectDetailLayout, fields []RecordFormField, recordTitle string,
	nameFieldValue func(string) string) *RecordDetailLayout {
	if layout == nil {
		return nil
	}
	visibleFields := make(map[string]bool, len(fields))
	for _, field := range fields {
		visibleFields[field.ID] = true
	}
	result := &RecordDetailLayout{}
	for _, tab := range layout.Tabs {
		projectedTab := RecordDetailTab{ID: tab.ID, Name: tab.Name, Groups: []ProjectDetailLayoutGroup{},
			RelatedViews: projectDetailRelatedViews(tab.RelatedViews, recordTitle, nameFieldValue)}
		for _, group := range tab.Groups {
			group.FieldIDs = filterReleaseItems(group.FieldIDs, func(id string) bool { return visibleFields[id] })
			if len(group.FieldIDs) != 0 {
				projectedTab.Groups = append(projectedTab.Groups, group)
			}
		}
		if len(projectedTab.Groups)+len(projectedTab.RelatedViews) != 0 {
			result.Tabs = append(result.Tabs, projectedTab)
		}
	}
	if len(result.Tabs) == 0 {
		return nil
	}
	return result
}

// The paged view authorizes fields before projecting cells. The layout only
// supplies source controls and built-in columns.
func projectDetailRelatedViews(views []ProjectDetailRelatedView, recordTitle string, nameFieldValue func(string) string) []RecordDetailRelatedView {
	var result []RecordDetailRelatedView
	for _, view := range views {
		projected := RecordDetailRelatedView{ID: view.ID, Name: resolveRelatedViewName(view, recordTitle, nameFieldValue),
			Mode:    view.Mode,
			Sources: make([]RecordDetailRelatedViewSource, 0, len(view.Sources)),
			Columns: make([]RecordDetailRelatedViewColumn, 0, len(view.Columns))}
		for _, source := range view.Sources {
			projected.Sources = append(projected.Sources, RecordDetailRelatedViewSource{
				ID: source.ID, Name: source.Name, RelationID: source.RelationID, Direction: source.Direction,
				CrossSpaceFieldID: source.CrossSpaceFieldID, ReadOnly: source.TypeID != "",
			})
		}
		for _, column := range view.Columns {
			if column.Kind == "field" || column.Kind == "aggregate" {
				continue
			}
			projected.Columns = append(projected.Columns, RecordDetailRelatedViewColumn{Kind: column.Kind})
		}
		result = append(result, projected)
	}
	return result
}

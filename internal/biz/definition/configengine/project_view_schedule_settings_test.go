package configengine

import (
	"slices"
	"testing"

	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

func TestProjectViewScheduleSettingsValidationAndPortability(t *testing.T) {
	columns := []string{"__status"}
	filter := &ProjectViewScheduleNodeFilter{Name: "  Implement  ", Statuses: []string{"completed", "active"}, AssigneeIDs: []string{"staff-b", "staff-a"}}
	settings := &ProjectViewScheduleSettings{Columns: &columns, NodeFilter: filter,
		Levels: []ProjectViewScheduleLevel{{Level: 3, Columns: &columns}, {Level: 2, Columns: &columns}}}
	normalized, err := NormalizeProjectViewScheduleSettings(settings, projectViewModeTree)
	if err != nil || normalized.Levels[0].Level != 2 || normalized.NodeFilter.Name != "Implement" ||
		!slices.Equal(normalized.NodeFilter.Statuses, []string{"active", "completed"}) ||
		!slices.Equal(normalized.NodeFilter.AssigneeIDs, []string{"staff-a", "staff-b"}) || settings.Levels[0].Level != 3 || filter.Name != "  Implement  " {
		t.Fatalf("schedule settings did not normalize independently: %+v, %v", normalized, err)
	}
	for _, mode := range []string{"list", "board", "metrics"} {
		if _, err := NormalizeProjectViewScheduleSettings(settings, mode); err == nil {
			t.Errorf("a %s view accepted tree-only schedule levels", mode)
		}
	}
	for _, levels := range [][]ProjectViewScheduleLevel{
		{{Level: 1, Columns: &columns}}, {{Level: 11, Columns: &columns}}, {{Level: 2}},
		{{Level: 2, Columns: &columns}, {Level: 2, Columns: &columns}},
	} {
		if _, err := NormalizeProjectViewScheduleSettings(&ProjectViewScheduleSettings{Levels: levels}, projectViewModeTree); err == nil {
			t.Errorf("invalid schedule levels accepted: %+v", levels)
		}
	}
	for _, statuses := range [][]string{{"done"}, {"completed", "completed"}} {
		if _, err := NormalizeProjectViewScheduleSettings(&ProjectViewScheduleSettings{NodeFilter: &ProjectViewScheduleNodeFilter{Statuses: statuses}}, "list"); err == nil {
			t.Errorf("invalid node status selection accepted: %+v", statuses)
		}
	}
	catalog := ViewCatalog{Members: map[string]bool{"staff-a": true}}
	if err := catalog.ValidateSchedule(normalized, ProjectHierarchyTree{}, nil); err == nil {
		t.Fatal("node assignee outside the project was accepted")
	}
	if err := validateTemplateViewPortability(ViewInput{Mode: "list", Schedule: normalized}, catalog); err == nil {
		t.Fatal("a project member filter was accepted in a portable schedule view")
	}
	definition := &ProjectDefinition{HierarchyTrees: []ProjectHierarchyTree{{ID: "delivery", RootTypeID: "issue",
		Levels: []ProjectHierarchyTreeLevel{{Kind: "hierarchy", TypeID: "issue"}, {Kind: "hierarchy", TypeID: "issue"}}}}}
	catalog.Definition, catalog.Types = definition, map[string]Type{"issue": {ID: "issue"}}
	input := ViewInput{TypeID: "issue", Mode: projectViewModeTree, Tree: &ProjectTreeViewSettings{TreeID: "delivery", Depth: 2},
		Schedule: &ProjectViewScheduleSettings{Levels: []ProjectViewScheduleLevel{{Level: 3, Columns: &columns}}}}
	if err := catalog.Validate(input); err == nil {
		t.Fatal("a schedule level defined in the tree but outside the view's selected depth was accepted")
	}
	input.Tree.Depth = 3
	if err := catalog.Validate(input); err != nil {
		t.Fatalf("a schedule level within the view's selected depth was rejected: %v", err)
	}
}

func TestProjectViewCalendarUsesDateFieldsOfTheType(t *testing.T) {
	fields := map[string]Field{"due": {ID: "due", Kind: "date"}, "began": {ID: "began", Kind: "date"}, "span": {ID: "span", Kind: "date_range"}, "note": {ID: "note", Kind: "text"}}
	for _, test := range []struct {
		layout, start, end string
		valid              bool
	}{
		{"calendar", "due", "", true}, {"gantt", "began", "due", true}, {"table", "span", "", true}, {"", "span", "", true},
		{"calendar", "span", "due", false}, {"calendar", "due", "span", false}, {"calendar", "note", "", false}, {"calendar", "due", "note", false},
		{"calendar", "gone", "", false}, {"calendar", "due", "due", false}, {"calendar", "", "due", false}, {"month", "due", "", false},
	} {
		settings, err := NormalizeProjectViewScheduleSettings(&ProjectViewScheduleSettings{Layout: test.layout,
			Calendar: &viewsmodel.ProjectViewCalendarSettings{StartFieldID: test.start, EndFieldID: test.end}}, "list")
		if err == nil {
			err = ViewCatalog{}.ValidateSchedule(settings, ProjectHierarchyTree{}, fields)
		}
		if (err == nil) != test.valid {
			t.Errorf("%+v: %v", test, err)
		}
	}
}

func TestProjectViewScheduleAppearance(t *testing.T) {
	fields := map[string]Field{"priority": {ID: "priority", Kind: "select"}, "labels": {ID: "labels", Kind: "multi_select"}}
	for _, test := range []struct {
		zoom  string
		by    *viewsmodel.ViewGroupBy
		valid bool
	}{
		{"", nil, true}, {"day", nil, true}, {"year", &viewsmodel.ViewGroupBy{Property: "status"}, true},
		{"quarter", &viewsmodel.ViewGroupBy{FieldID: "priority"}, true}, {"hour", nil, false},
		{"", &viewsmodel.ViewGroupBy{}, false}, {"", &viewsmodel.ViewGroupBy{Property: "priority"}, false},
		{"", &viewsmodel.ViewGroupBy{FieldID: "labels"}, false}, {"", &viewsmodel.ViewGroupBy{FieldID: "gone"}, false},
	} {
		settings, err := NormalizeProjectViewScheduleSettings(&ProjectViewScheduleSettings{Zoom: test.zoom, ColorBy: test.by}, "list")
		if err == nil {
			err = ViewCatalog{}.ValidateSchedule(settings, ProjectHierarchyTree{}, fields)
		}
		if (err == nil) != test.valid {
			t.Errorf("%q %+v: %v", test.zoom, test.by, err)
		}
	}
}

func TestProjectViewScheduleTemplateImportRewritesIndependentColumns(t *testing.T) {
	ordinaryColumns := []string{"__type"}
	scheduleColumns := []string{"__schedule", "planned"}
	required := false
	view := ProjectTemplateSharedView{SourceID: "timeline", ViewInput: ViewInput{TypeID: "issue", Mode: projectViewModeTree,
		GroupBy: &viewsmodel.ViewGroupBy{FieldID: "planned"},
		Columns: &ordinaryColumns, Tree: &ProjectTreeViewSettings{TreeID: "delivery", Depth: 2},
		Schedule: &ProjectViewScheduleSettings{Columns: &scheduleColumns,
			Levels:     []ProjectViewScheduleLevel{{Level: 2, Columns: &scheduleColumns}},
			NodeFilter: &ProjectViewScheduleNodeFilter{ScheduleRequired: &required, Statuses: []string{"active"}}, ShowTasks: true,
			Layout: "calendar", Calendar: &viewsmodel.ProjectViewCalendarSettings{StartFieldID: "planned"},
			Zoom: "week", ColorBy: &viewsmodel.ViewGroupBy{FieldID: "planned"}},
	}}
	field := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "planned"}
	component := projectImportComponent{Ref: ProjectTemplateImportReference{Kind: projectTemplateComponentSharedView, ID: view.SourceID}, Definition: view}
	imported := rewriteProjectImportComponent(component, map[ProjectTemplateImportReference]string{field: "local-planned"}, "", "Timeline")
	field.ID = "local-planned"
	got := imported.Definition.(ProjectTemplateSharedView)
	if !slices.Contains(imported.Dependencies, field) || !slices.Equal(*got.Columns, ordinaryColumns) ||
		!slices.Equal(*got.Schedule.ColumnsForLevel(1), []string{"__schedule", "local-planned"}) ||
		!slices.Equal(*got.Schedule.ColumnsForLevel(2), []string{"__schedule", "local-planned"}) || got.Schedule.ColumnsForLevel(3) != nil ||
		got.Schedule.Layout != "calendar" || got.Schedule.Calendar.StartFieldID != "local-planned" || view.Schedule.Calendar.StartFieldID != "planned" ||
		got.Schedule.Zoom != "week" || got.Schedule.ColorBy.FieldID != "local-planned" || got.GroupBy.FieldID != "local-planned" || view.GroupBy.FieldID != "planned" ||
		!got.Schedule.ShowTasks || got.Schedule.NodeFilter.ScheduleRequired == nil || *got.Schedule.NodeFilter.ScheduleRequired {
		t.Fatalf("template import did not preserve independent schedule columns and filters: %+v", got.Schedule)
	}
	(*got.Schedule.Columns)[1] = "changed"
	*got.Schedule.NodeFilter.ScheduleRequired = true
	if required || scheduleColumns[1] != "planned" {
		t.Fatal("template import mutated the source schedule settings")
	}
}

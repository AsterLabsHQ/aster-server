package configengine

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

func TestSavedViewGroupBy(t *testing.T) {
	catalog := ViewCatalog{Types: map[string]Type{"issue": {ID: "issue", Fields: []Field{
		{ID: "labels", Kind: "multi_select"}, {ID: "note", Kind: "text"}, {ID: "score", Kind: "select", Formula: &FormulaDefinition{}},
		{ID: "secret", Kind: "select", ReadGroupIDs: []string{"managers"}},
	}}}}
	lanes := &viewsmodel.ProjectBoardViewSettings{SwimlaneBy: &viewsmodel.BoardSwimlaneBy{Property: "assignee"}}
	for _, test := range []struct {
		name  string
		input ViewInput
		code  string
	}{
		{"table by status", ViewInput{Mode: "list", GroupBy: &viewsmodel.ViewGroupBy{Property: "status"}}, ""},
		{"table by field", ViewInput{Mode: "list", TypeID: "issue", GroupBy: &viewsmodel.ViewGroupBy{FieldID: "labels"}}, ""},
		{"board by assignee", ViewInput{Mode: "board", GroupBy: &viewsmodel.ViewGroupBy{Property: "assignee"}}, ""},
		{"lanes on status columns", ViewInput{Mode: "board", Board: lanes, GroupBy: &viewsmodel.ViewGroupBy{Property: "status"}}, ""},
		{"lanes on assignee columns", ViewInput{Mode: "board", Board: lanes, GroupBy: &viewsmodel.ViewGroupBy{Property: "assignee"}}, "invalid_view_board"},
		{"field without type", ViewInput{Mode: "list", GroupBy: &viewsmodel.ViewGroupBy{FieldID: "labels"}}, "invalid_view_grouping"},
		{"both groupings", ViewInput{Mode: "board", TypeID: "issue", GroupFieldID: "labels", GroupBy: &viewsmodel.ViewGroupBy{Property: "type"}}, "invalid_view_grouping"},
		{"two keys", ViewInput{Mode: "list", TypeID: "issue", GroupBy: &viewsmodel.ViewGroupBy{FieldID: "labels", Property: "type"}}, "invalid_view_grouping"},
		{"metrics", ViewInput{Mode: "metrics", GroupBy: &viewsmodel.ViewGroupBy{Property: "type"}}, "invalid_view_grouping"},
		{"text field", ViewInput{Mode: "list", TypeID: "issue", GroupBy: &viewsmodel.ViewGroupBy{FieldID: "note"}}, "unknown_view_group"},
		{"formula field", ViewInput{Mode: "list", TypeID: "issue", GroupBy: &viewsmodel.ViewGroupBy{FieldID: "score"}}, "unknown_view_group"},
		{"protected field", ViewInput{Mode: "list", TypeID: "issue", GroupBy: &viewsmodel.ViewGroupBy{FieldID: "secret"}}, "project_view_criteria_audience_conflict"},
	} {
		test.input.Name, test.input.Visibility = "分组", "shared"
		err := NormalizeView(&test.input)
		if err == nil {
			err = catalog.Validate(test.input)
		}
		if test.code == "" && err != nil || test.code != "" && formulaTestErrCode(err) != test.code {
			t.Errorf("%s: %v, want %q", test.name, err, test.code)
		}
	}
	stored := ViewInput{GroupBy: &viewsmodel.ViewGroupBy{Property: "type"}}
	if KeptViewGroupBy(stored, "board") != stored.GroupBy || KeptViewGroupBy(stored, "tree") != nil {
		t.Fatal("a grouping stays only in a view that can use it")
	}
}

func TestSavedViewBoardSettings(t *testing.T) {
	catalog := ViewCatalog{
		Types: map[string]Type{"issue": {ID: "issue", Fields: []Field{
			{ID: "priority", Kind: "select"},
			{ID: "labels", Kind: "multi_select"},
			{ID: "region", Kind: "select", Options: []Option{{ID: "city", ParentID: "province"}}},
			{ID: "secret", Kind: "select", ReadGroupIDs: []string{"managers"}},
		}}},
		WorkflowStatuses: map[string]map[string]bool{"issue": {"open": true, "done": true}},
		BoardHistorical:  map[string]map[string]bool{"issue": {"review": true}},
	}
	input := ViewInput{Name: "看板", Visibility: "shared", Mode: "board", TypeID: "issue"}
	legacy, err := MarshalProjectViewSettings(input, "")
	if err != nil || bytes.Contains(legacy, []byte(`"board":`)) {
		t.Fatalf("legacy board = %s, %v", legacy, err)
	}
	limits := []viewsmodel.BoardColumnLimit{{StatusID: "review", Limit: 3}, {StatusID: "open", Limit: 4}}
	input.Board = &viewsmodel.ProjectBoardViewSettings{SwimlaneBy: &viewsmodel.BoardSwimlaneBy{FieldID: "priority"}, ColumnLimits: limits}
	if err := NormalizeView(&input); err != nil {
		t.Fatal(err)
	}
	if err := catalog.Validate(input); err != nil {
		t.Fatal(err)
	}
	if input.Board.ColumnLimits[0].StatusID != "open" || limits[0].StatusID != "review" {
		t.Fatal("column limits must be canonical without reordering the submitted slice")
	}
	raw, err := MarshalProjectViewSettings(input, "")
	if err != nil {
		t.Fatal(err)
	}
	var stored StoredProjectViewSettings
	if err := json.Unmarshal(raw, &stored); err != nil || !reflect.DeepEqual(input, stored.ViewInput) {
		t.Fatalf("stored board = %s, %v", raw, err)
	}
	catalog.BoardHistorical = nil
	if err := catalog.ValidateSaved(SavedView{ViewInput: input}); formulaTestErrCode(err) != "unknown_view_status" || len(input.Board.ColumnLimits) != 2 {
		t.Fatalf("retired status did not leave the saved view stale: %v", err)
	}
	for _, test := range []struct {
		name string
		by   viewsmodel.BoardSwimlaneBy
		code string
	}{
		{"assignee", viewsmodel.BoardSwimlaneBy{Property: "assignee"}, ""},
		{"missing", viewsmodel.BoardSwimlaneBy{}, "invalid_view_swimlane"},
		{"two keys", viewsmodel.BoardSwimlaneBy{FieldID: "priority", Property: "assignee"}, "invalid_view_swimlane"},
		{"unsupported", viewsmodel.BoardSwimlaneBy{Property: "status"}, "invalid_view_swimlane"},
		{"unknown", viewsmodel.BoardSwimlaneBy{FieldID: "missing"}, "invalid_view_swimlane"},
		{"multi", viewsmodel.BoardSwimlaneBy{FieldID: "labels"}, "invalid_view_swimlane"},
		{"hierarchy", viewsmodel.BoardSwimlaneBy{FieldID: "region"}, "invalid_view_swimlane"},
		{"restricted", viewsmodel.BoardSwimlaneBy{FieldID: "secret"}, "project_view_criteria_audience_conflict"},
	} {
		view := input
		view.Board = &viewsmodel.ProjectBoardViewSettings{SwimlaneBy: &test.by}
		if err := catalog.Validate(view); (err != nil && test.code == "") || formulaTestErrCode(err) != test.code {
			t.Errorf("%s: got %v, want %q", test.name, err, test.code)
		}
	}
	if (RecordFilterField{Kind: "select", Formula: true}).ValidSwimlane() {
		t.Fatal("formula accepted as a swimlane")
	}
	for _, columns := range [][]viewsmodel.BoardColumnLimit{
		{{StatusID: "open", Limit: 0}}, {{StatusID: "open", Limit: -1}}, {{StatusID: "bad id", Limit: 1}},
		{{StatusID: "open", Limit: 1}, {StatusID: "open", Limit: 2}}, make([]viewsmodel.BoardColumnLimit, 1001),
	} {
		view := input
		view.Board = &viewsmodel.ProjectBoardViewSettings{ColumnLimits: columns}
		if err := NormalizeView(&view); formulaTestErrCode(err) != "invalid_view_column_limit" {
			t.Errorf("invalid limits accepted: %v", err)
		}
	}
	for _, view := range []ViewInput{
		{Mode: "list", TypeID: "issue", Board: input.Board},
		{Mode: "board", TypeID: "issue", GroupFieldID: "priority", Board: input.Board},
		{Mode: "board", Board: input.Board},
	} {
		if err := catalog.Validate(view); err == nil {
			t.Errorf("invalid board accepted: %+v", view)
		}
	}
}

func TestSavedViewBoardProjectionAndEdit(t *testing.T) {
	catalog := ViewCatalog{
		WorkflowStatuses: map[string]map[string]bool{"visible": {"open": true}, "hidden": {"review": true, "secret": true}},
		BoardTypes:       map[string]bool{"visible": true},
	}
	limits := []viewsmodel.BoardColumnLimit{{StatusID: "review", Limit: 3}, {StatusID: "secret", Limit: 7}}
	board := &viewsmodel.ProjectBoardViewSettings{ColumnLimits: limits}
	if ids := catalog.BoardHistoryTypes("", board); !slices.Equal(ids, []string{"visible"}) {
		t.Fatalf("a hidden workflow suppressed visible history: %v", ids)
	}
	catalog.BoardHistorical = map[string]map[string]bool{"visible": {"review": true}}
	if got := catalog.ProjectSavedViewBoard(board, "", nil); got == nil || !slices.Equal(got.ColumnLimits, limits[:1]) {
		t.Fatalf("visible limits = %+v", got)
	}
	board.SwimlaneBy = &viewsmodel.BoardSwimlaneBy{FieldID: "secret"}
	stored := SavedView{ViewInput: ViewInput{Mode: "board", TypeID: "visible", Board: board, CriteriaAudience: ProjectViewCriteriaAdmins}}
	visible := stored
	visible.Board = catalog.ProjectSavedViewBoard(board, stored.TypeID, nil)
	if visible.Board.SwimlaneBy != nil || board.SwimlaneBy == nil || len(board.ColumnLimits) != 2 {
		t.Fatal("hidden lane was disclosed or settings were mutated")
	}
	edit := viewsmodel.ProjectViewEditInput{ReplaceCriteria: true, ViewInput: ViewInput{Mode: "board", TypeID: stored.TypeID}}
	if got, err := ResolveBoardEdit(stored, visible, edit, true); err != nil || got != board {
		t.Fatalf("omitted settings changed: %+v, %v", got, err)
	}
	for name, change := range map[string]func(*ViewInput){
		"mode":  func(in *ViewInput) { in.Mode = "list" },
		"group": func(in *ViewInput) { in.GroupFieldID = "priority" },
		"type":  func(in *ViewInput) { in.TypeID = "bug" },
	} {
		left := edit
		change(&left.ViewInput)
		if got, err := ResolveBoardEdit(stored, visible, left, true); err != nil || got != nil {
			t.Errorf("%s kept settings of another board: %+v, %v", name, got, err)
		}
		if _, err := ResolveBoardEdit(stored, visible, left, false); formulaTestErrCode(err) != "project_view_criteria_forbidden" {
			t.Errorf("%s dropped settings of a restricted view: %v", name, err)
		}
	}
	edit.BoardSpecified = true
	if got, err := ResolveBoardEdit(stored, visible, edit, true); err != nil || got != nil {
		t.Fatalf("explicit reset failed: %+v, %v", got, err)
	}
	edit.ReplaceCriteria = false
	for _, full := range []bool{false, true} {
		if _, err := ResolveBoardEdit(stored, visible, edit, full); formulaTestErrCode(err) != "project_view_criteria_forbidden" {
			t.Errorf("restricted clear succeeded: %v", err)
		}
	}
	edit.Board = visible.Board
	if got, err := ResolveBoardEdit(stored, visible, edit, false); err != nil || got != board {
		t.Fatalf("scoped save overwrote hidden settings: %+v, %v", got, err)
	}
}

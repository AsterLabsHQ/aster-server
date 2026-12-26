package importexport

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
)

func TestRecordImportValueParsers(t *testing.T) {
	members := newRecordImportMemberDirectory()
	members.add("lin", "lin.admin@example.com")
	members.add("zhou", "zhou_dev")

	// Display names ("林工", "周工") are NOT added and must never resolve.
	if id, ok := members.resolve("lin"); !ok || id != "lin" {
		t.Fatalf("expected member ID resolution, got %q %v", id, ok)
	}
	if id, ok := members.resolve("LIN.ADMIN@EXAMPLE.COM"); !ok || id != "lin" {
		t.Fatalf("expected case-insensitive login resolution, got %q %v", id, ok)
	}
	if _, ok := members.resolve("林工"); ok {
		t.Fatal("display name must never resolve as a member")
	}

	validUUID1 := "01961409-0ed9-720a-902a-100000000001"
	validUUID2 := "01961409-0ed9-720a-902a-100000000002"

	relDef := Relation{ID: "relates_req", Name: "关联需求", SourceTypeID: "bug", TargetTypeID: "requirement"}
	csDef := ProjectCrossSpaceFieldDefinition{ID: "delivery", Name: "跨空间交付", Contexts: []string{"create"}}

	fieldText := Field{ID: "note", Name: "备注", Kind: "text"}
	fieldRich := Field{ID: "desc", Name: "详情", Kind: "rich_text"}
	fieldURL := Field{ID: "homepage", Name: "链接", Kind: "url"}
	fieldNum := Field{ID: "score", Name: "评分", Kind: "number"}
	fieldPct := Field{ID: "progress", Name: "进度", Kind: "percentage"}
	fieldBool := Field{ID: "urgent", Name: "紧急", Kind: "boolean"}
	fieldDate := Field{ID: "found_at", Name: "发现日期", Kind: "date"}
	fieldRange := Field{ID: "window", Name: "窗口期", Kind: "date_range"}
	fieldSelect := Field{ID: "severity", Name: "严重程度", Kind: "select", Options: []importexportbiz.Option{
		{ID: "s1", Label: "致命"}, {ID: "s2", Label: "一般"}, {ID: "dup1", Label: "重名"}, {ID: "dup2", Label: "重名"},
	}}
	fieldMulti := Field{ID: "modules", Name: "模块", Kind: "multi_select", Options: []importexportbiz.Option{
		{ID: "m1", Label: "后端"}, {ID: "m2", Label: "接口"},
	}}
	fieldMember := Field{ID: "reviewer", Name: "复核人", Kind: "member"}
	fieldMultiMember := Field{ID: "watchers", Name: "关注人", Kind: "multi_member"}
	fieldTags := Field{ID: "labels", Name: "标签", Kind: "tags"}
	fieldCompound := Field{ID: "steps", Name: "步骤", Kind: "compound"}

	rules := testCellRules()
	schema := recordImportSchemaContext{
		cellRules: rules,
		typeID:    "bug",
		kind:      ProjectWorkItemType{ID: "bug"},
		byID:      make(map[string]recordImportTarget),
		byName:    make(map[string][]recordImportTarget),
	}
	schema.addTarget(recordImportTarget{ID: importexportbiz.ImportColTitle, Name: recordExportColumnTitles[importexportbiz.ImportColTitle], Category: "builtin", FieldKind: "text", Required: true, Writable: true})
	schema.addTarget(recordImportTarget{ID: importexportbiz.ImportColParent, Name: recordExportColumnTitles[importexportbiz.ImportColParent], Category: "builtin", FieldKind: "parent", Writable: true})
	schema.addTarget(recordImportTarget{ID: importexportbiz.ImportColAssignees, Name: recordExportColumnTitles[importexportbiz.ImportColAssignees], Category: "builtin", FieldKind: "multi_member", Writable: true})
	schema.addTarget(recordImportTarget{ID: importexportbiz.ImportColSchedule, Name: recordExportColumnTitles[importexportbiz.ImportColSchedule], Category: "builtin", FieldKind: "schedule", Writable: true})
	// The work-item owner makes validation decisions. These rejections
	// assert that the importer passes it the canonical field value and keeps
	// the error associated with the original source column.
	rejectedValues := map[string]string{
		"desc":     `"bad\u0007ctrl"`,
		"homepage": `"ftp://invalid"`,
		"progress": "105",
		"window":   `{"startDate":"2026-12-10","endDate":"2026-12-01"}`,
		"labels":   `["dup","dup"]`,
		"steps":    `[{"done":true}]`,
	}
	for _, f := range []*Field{
		&fieldText, &fieldRich, &fieldURL, &fieldNum, &fieldPct, &fieldBool,
		&fieldDate, &fieldRange, &fieldSelect, &fieldMulti, &fieldMember,
		&fieldMultiMember, &fieldTags, &fieldCompound,
	} {
		f.ValidateValue = func(value json.RawMessage) error {
			if string(value) == rejectedValues[f.ID] {
				return invalid("invalid_field_value", "work-item validation rejected the value")
			}
			return nil
		}
		schema.addTarget(recordImportTarget{ID: f.ID, Name: f.Name, Category: "field", FieldKind: f.Kind, Options: f.Options, Writable: true, Field: f})
	}
	schema.addTarget(recordImportTarget{
		ID: importexportbiz.ImportRelationPrefix + relDef.ID, Name: relDef.Name, Category: "relation", FieldKind: "relation",
		Writable: true, Relation: &relDef, RelationDirection: "forward",
	})
	schema.addTarget(recordImportTarget{
		ID: importexportbiz.ImportCrossSpacePrefix + csDef.ID, Name: csDef.Name, Category: "cross_space_field", FieldKind: "cross_space_relation",
		Writable: true, CrossSpaceField: &csDef, CrossSpaceRelationID: "cs_rel_1", CrossSpacePeerProjectID: "peer_proj",
	})

	columns := []importexportbiz.RecordImportColumn{
		{Index: 0, RawHeader: importexportbiz.ImportColTitle, Target: importexportbiz.ImportColTitle, Status: "matched"},
		{Index: 1, RawHeader: importexportbiz.ImportColParent, Target: importexportbiz.ImportColParent, Status: "matched"},
		{Index: 2, RawHeader: importexportbiz.ImportColAssignees, Target: importexportbiz.ImportColAssignees, Status: "matched"},
		{Index: 3, RawHeader: importexportbiz.ImportColSchedule, Target: importexportbiz.ImportColSchedule, Status: "matched"},
		{Index: 4, RawHeader: "note", Target: "note", Status: "matched"},
		{Index: 5, RawHeader: "desc", Target: "desc", Status: "matched"},
		{Index: 6, RawHeader: "homepage", Target: "homepage", Status: "matched"},
		{Index: 7, RawHeader: "score", Target: "score", Status: "matched"},
		{Index: 8, RawHeader: "progress", Target: "progress", Status: "matched"},
		{Index: 9, RawHeader: "urgent", Target: "urgent", Status: "matched"},
		{Index: 10, RawHeader: "found_at", Target: "found_at", Status: "matched"},
		{Index: 11, RawHeader: "window", Target: "window", Status: "matched"},
		{Index: 12, RawHeader: "severity", Target: "severity", Status: "matched"},
		{Index: 13, RawHeader: "modules", Target: "modules", Status: "matched"},
		{Index: 14, RawHeader: "reviewer", Target: "reviewer", Status: "matched"},
		{Index: 15, RawHeader: "watchers", Target: "watchers", Status: "matched"},
		{Index: 16, RawHeader: "labels", Target: "labels", Status: "matched"},
		{Index: 17, RawHeader: "steps", Target: "steps", Status: "matched"},
		{Index: 18, RawHeader: importexportbiz.ImportRelationPrefix + relDef.ID, Target: importexportbiz.ImportRelationPrefix + relDef.ID, Status: "matched"},
		{Index: 19, RawHeader: importexportbiz.ImportCrossSpacePrefix + csDef.ID, Target: importexportbiz.ImportCrossSpacePrefix + csDef.ID, Status: "matched"},
	}

	// Happy path covering every single field type at once
	validCells := []string{
		"登录超时",
		"#3",
		"lin | zhou_dev",
		"2026/12/01 ~ 2026-12-10",
		"文本说明",
		"# Markdown\n- 条目",
		"https://ones.example.com/docs",
		"-007.5",
		"85%",
		"是",
		"46357", // Excel serial date 2026-12-01
		"2026/12/02 ～ 2026/12/08",
		"致命",
		"m1 | 接口",
		"LIN.ADMIN@EXAMPLE.COM",
		"lin|zhou_dev",
		"P0 | 回归",
		`[{"action":"复现步骤","done":true}]`,
		validUUID1 + " | " + validUUID2,
		validUUID2,
	}
	parsed := parseImportRow(schema, columns, members, 4, validCells)
	if len(parsed.errors) != 0 {
		t.Fatalf("expected valid row without errors, got %+v", parsed.errors)
	}
	if parsed.input.Title != "登录超时" || parsed.parentRowRef != 3 || !slices.Equal(parsed.input.AssigneeIDs, []string{"lin", "zhou"}) {
		t.Fatalf("unexpected builtin parse result: %+v", parsed)
	}
	if parsed.input.Schedule == nil || parsed.input.Schedule.StartDate != "2026-12-01" || parsed.input.Schedule.DueDate != "2026-12-10" {
		t.Fatalf("unexpected schedule: %+v", parsed.input.Schedule)
	}
	if string(parsed.input.Values["score"]) != "-7.5" ||
		string(parsed.input.Values["progress"]) != "85" ||
		string(parsed.input.Values["urgent"]) != "true" ||
		string(parsed.input.Values["found_at"]) != `"2026-12-01"` ||
		string(parsed.input.Values["severity"]) != `"s1"` ||
		string(parsed.input.Values["modules"]) != `["m1","m2"]` ||
		string(parsed.input.Values["reviewer"]) != `"lin"` ||
		string(parsed.input.Values["watchers"]) != `["lin","zhou"]` ||
		string(parsed.input.Values["labels"]) != `["P0","回归"]` {
		t.Fatalf("unexpected parsed custom field values: %#v", parsed.input.Values)
	}
	var dr struct {
		StartDate string `json:"startDate"`
		EndDate   string `json:"endDate"`
	}
	if err := json.Unmarshal(parsed.input.Values["window"], &dr); err != nil || dr.StartDate != "2026-12-02" || dr.EndDate != "2026-12-08" {
		t.Fatalf("unexpected date_range value: %s %v", parsed.input.Values["window"], err)
	}
	if len(parsed.input.InitialLinks) != 2 || len(parsed.input.CrossSpaceFieldValues["delivery"]) != 1 {
		t.Fatalf("unexpected parsed links: initial=%+v crossSpace=%+v", parsed.input.InitialLinks, parsed.input.CrossSpaceFieldValues)
	}

	// Schedule partial forms ("start ~" and "~ end") + boolean false variants
	for _, tc := range []struct {
		raw   string
		start string
		due   string
	}{
		{"2026-12-01 ~", "2026-12-01", ""},
		{"~ 2026/12/15", "", "2026-12-15"},
	} {
		sched, err := parseImportSchedule(rules, tc.raw, false)
		if err != nil || sched == nil || sched.StartDate != tc.start || sched.DueDate != tc.due {
			t.Fatalf("parseImportSchedule(%q) = %+v, %v", tc.raw, sched, err)
		}
	}
	for _, falseRaw := range []string{"否", "false", "FALSE", "0", "no"} {
		v, err := parseImportBoolean(falseRaw)
		if err != nil || string(v) != "false" {
			t.Fatalf("parseImportBoolean(%q) = %s, %v", falseRaw, v, err)
		}
	}

	// Negative cases across every field type:
	// parent=#0, display-name assignees, inverted schedule, rich_text ctrl char,
	// bad url, bad number, percentage > 100, bad boolean, bad date, inverted date_range,
	// ambiguous select label, duplicate multi_select, display-name member, duplicate multi_member,
	// duplicate tags, compound missing required child, duplicate relation, invalid cross-space ID.
	badCells := []string{
		"合法标题",
		"#0",
		"林工",
		"2026-12-10 ~ 2026-12-01",
		"ok",
		"bad\x07ctrl",
		"ftp://invalid",
		"12px",
		"105%",
		"maybe",
		"not-a-date",
		"2026-12-10 ~ 2026-12-01",
		"重名",
		"m1|后端",
		"周工",
		"lin|lin.admin@example.com",
		"dup|dup",
		`[{"done":true}]`,
		validUUID1 + "|" + validUUID1,
		"not-a-uuid",
	}
	badParsed := parseImportRow(schema, columns, members, 5, badCells)
	expectedErrCols := []string{
		importexportbiz.ImportColParent, importexportbiz.ImportColAssignees, importexportbiz.ImportColSchedule,
		"desc", "homepage", "score", "progress", "urgent",
		"found_at", "window", "severity", "modules", "reviewer",
		"watchers", "labels", "steps",
		importexportbiz.ImportRelationPrefix + relDef.ID, importexportbiz.ImportCrossSpacePrefix + csDef.ID,
	}
	for _, col := range expectedErrCols {
		if !badParsed.erroredColumns[col] {
			t.Fatalf("expected parse error on column %q, got errors: %+v", col, badParsed.errors)
		}
	}
}

func TestRecordImportParentGraphValidation(t *testing.T) {
	// 1. Valid backward reference (#4 -> #5) and multi-level chain up to depth 10, depth 11 fails
	rowNumbers := make([]int, 0, 12)
	refs := make(map[int]int)
	// Row 3 has existing DB parent at depth 1 (root->row3 is 1 edge), then 4->3 (depth 2)...12->11 (depth 10 OK), 13->12 (depth 11 FAIL)
	for r := 3; r <= 13; r++ {
		rowNumbers = append(rowNumbers, r)
		if r > 3 {
			refs[r] = r - 1
		}
	}
	res := validateRecordImportParentGraph(recordImportParentGraphInput{
		RowNumbers:           rowNumbers,
		ParentRowRefs:        refs,
		ExistingParentDepths: map[int]int{3: 1},
		AllowSelfRowParent:   true,
		MaxDepth:             maxRecordHierarchyDepth,
	})
	for r := 3; r <= 12; r++ {
		if len(res.Errors[r]) != 0 {
			t.Fatalf("row %d (depth %d) should be valid, got %+v", r, r-2, res.Errors[r])
		}
	}
	if len(res.Errors[13]) != 1 || res.Errors[13][0].Code != "record_hierarchy_too_deep" {
		t.Fatalf("row 13 (depth 11) expected record_hierarchy_too_deep, got %+v", res.Errors[13])
	}

	// 2. Cycles (self-ref, 2-cycle, tail into cycle), missing row ref, and cascading parent errors
	res2 := validateRecordImportParentGraph(recordImportParentGraphInput{
		RowNumbers: []int{3, 4, 5, 6, 7, 8, 9, 10},
		ParentRowRefs: map[int]int{
			3:  3,  // self-cycle
			4:  5,  // 2-cycle with 5
			5:  4,  // 2-cycle with 4
			6:  4,  // tail pointing into cycle -> parent_row_has_errors
			7:  99, // missing row -> invalid_parent_reference
			9:  8,  // parent row 8 has own error -> parent_row_has_errors
			10: 9,  // grandparent row 8 failed -> cascading parent_row_has_errors
		},
		HasOwnErrors:       map[int]bool{8: true},
		AllowSelfRowParent: true,
		MaxDepth:           maxRecordHierarchyDepth,
	})
	wantCodes := map[int]string{
		3:  "record_hierarchy_cycle",
		4:  "record_hierarchy_cycle",
		5:  "record_hierarchy_cycle",
		6:  "parent_row_has_errors",
		7:  "invalid_parent_reference",
		9:  "parent_row_has_errors",
		10: "parent_row_has_errors",
	}
	for rowNum, wantCode := range wantCodes {
		if len(res2.Errors[rowNum]) == 0 || res2.Errors[rowNum][0].Code != wantCode {
			t.Fatalf("row %d expected %q, got %+v", rowNum, wantCode, res2.Errors[rowNum])
		}
	}
	if res2.ValidRowLinks[3] != 0 || res2.ValidRowLinks[4] != 0 || res2.ValidRowLinks[5] != 0 {
		t.Fatalf("cyclic rows must not produce ValidRowLinks: %+v", res2.ValidRowLinks)
	}

	// 3. Disallowed self-row parent (non-task without self-type hierarchy relation)
	res3 := validateRecordImportParentGraph(recordImportParentGraphInput{
		RowNumbers:         []int{3, 4},
		ParentRowRefs:      map[int]int{4: 3},
		AllowSelfRowParent: false,
	})
	if len(res3.Errors[4]) != 1 || res3.Errors[4][0].Code != "invalid_hierarchy_parent_type" {
		t.Fatalf("expected invalid_hierarchy_parent_type, got %+v", res3.Errors[4])
	}

	// 4. SelfParentSourceMax enforcement
	maxChildren := 1
	res4 := validateRecordImportParentGraph(recordImportParentGraphInput{
		RowNumbers:          []int{3, 4, 5},
		ParentRowRefs:       map[int]int{4: 3, 5: 3},
		AllowSelfRowParent:  true,
		SelfParentSourceMax: &maxChildren,
	})
	if len(res4.Errors[4]) != 0 || len(res4.Errors[5]) != 1 || res4.Errors[5][0].Code != "relation_limit" {
		t.Fatalf("expected second child to hit relation_limit, got row4=%+v row5=%+v", res4.Errors[4], res4.Errors[5])
	}
}

func TestEvaluateRecordImportColumnMappings(t *testing.T) {
	schema := recordImportSchemaContext{
		typeID: "bug",
		byID:   make(map[string]recordImportTarget),
		byName: make(map[string][]recordImportTarget),
	}
	schema.addTarget(recordImportTarget{ID: importexportbiz.ImportColTitle, Name: "名称", Category: "builtin", FieldKind: "text", Writable: true})
	schema.addTarget(recordImportTarget{ID: "severity", Name: "严重程度", Category: "field", FieldKind: "select", Writable: true})
	schema.addTarget(recordImportTarget{ID: "calc", Name: "总分", Category: "field", FieldKind: "formula", Writable: false, ReadOnlyReason: "公式字段为自动计算只读字段，不能导入"})
	schema.addTarget(recordImportTarget{ID: "secret", Name: "机密字段", Category: "field", FieldKind: "text", Hidden: true})
	schema.addTarget(recordImportTarget{ID: importexportbiz.ImportRelationPrefix + "secret-peer", Name: "机密关系", Category: "relation", FieldKind: "relation", Hidden: true})

	evaluated := evaluateRecordImportColumnMappings(schema, []importexportbiz.RecordImportColumn{
		{Index: 0, RawHeader: "标题", Target: importexportbiz.ImportColTitle},
		{Index: 1, RawHeader: "旧列", Ignored: true, Target: "severity"},
		{Index: 2, RawHeader: "公式列", Target: "calc"},
		{Index: 3, RawHeader: "secret", Target: "secret"},
		{Index: 4, RawHeader: "重复标题", Target: importexportbiz.ImportColTitle},
		{Index: 5, RawHeader: "未知列", Target: "does_not_exist"},
		{Index: 6, RawHeader: "机密关联猜测", Target: importexportbiz.ImportRelationPrefix + "secret-peer"},
	})
	if evaluated[0].Status != "error" || evaluated[0].ErrorCode != "duplicate_column_mapping" ||
		evaluated[4].Status != "error" || evaluated[4].ErrorCode != "duplicate_column_mapping" {
		t.Fatalf("expected duplicate_column_mapping on cols 0 and 4: %+v %+v", evaluated[0], evaluated[4])
	}
	if evaluated[1].Status != "ignored" || evaluated[1].Target != "" {
		t.Fatalf("ignored column must clear target: %+v", evaluated[1])
	}
	if evaluated[2].Status != "error" || evaluated[2].ErrorCode != "read_only_field" {
		t.Fatalf("formula column must fail with read_only_field: %+v", evaluated[2])
	}
	for _, index := range []int{3, 6} {
		column := evaluated[index]
		if column.Status != "error" || column.ErrorCode != "unknown_column" || column.TargetName != "" || column.TargetKind != "" {
			t.Fatalf("hidden field or relation must evaluate like an absent target: %+v", column)
		}
	}
	if evaluated[5].Status != "error" || evaluated[5].ErrorCode != "unknown_column" {
		t.Fatalf("unknown target must fail with unknown_column: %+v", evaluated[5])
	}
}

func testCellRules() CellRules {
	return CellRules{
		NormalizeTitle: func(value string) (string, error) {
			return strings.TrimSpace(value), nil
		},
		NormalizeAssignees: func(ids []string) ([]string, error) {
			slices.Sort(ids)
			return slices.Compact(ids), nil
		},
		NormalizeSchedule: func(schedule *Schedule) (*Schedule, error) {
			if schedule.StartDate != "" && schedule.DueDate != "" && schedule.StartDate > schedule.DueDate {
				return nil, invalid("invalid_schedule_range", "work-item validation rejected the schedule")
			}
			return schedule, nil
		},
	}
}

func TestRecordImportCascadingOptionResolution(t *testing.T) {
	options := []importexportbiz.Option{
		{ID: "r_hw", Label: "硬件"},
		{ID: "r_sw", Label: "软件"},
		{ID: "hw_sub", Label: "核心", ParentID: "r_hw"},
		{ID: "sw_sub", Label: "核心", ParentID: "r_sw"},
		{ID: "hw_leaf", Label: "芯片", ParentID: "hw_sub"},
		{ID: "hw_dup", Label: "其他", ParentID: "hw_sub"},
		{ID: "sw_dup", Label: "其他", ParentID: "sw_sub"},
	}
	// Unique label resolves directly.
	if id, err := resolveImportOption(options, "芯片"); err != nil || id != "hw_leaf" {
		t.Fatalf("unique label = (%q, %v), want hw_leaf", id, err)
	}
	// Ambiguous bare label is rejected with ambiguous_field_option.
	if _, err := resolveImportOption(options, "其他"); !errs.HasCode(err, "ambiguous_field_option") {
		t.Fatalf("ambiguous label error = %v, want ambiguous_field_option", err)
	}
	// Full cascading path disambiguates duplicate labels at any level.
	if id, err := resolveImportOption(options, "硬件 / 核心 / 其他"); err != nil || id != "hw_dup" {
		t.Fatalf("full path hw_dup = (%q, %v)", id, err)
	}
	if id, err := resolveImportOption(options, "软件 / 核心 / 其他"); err != nil || id != "sw_dup" {
		t.Fatalf("full path sw_dup = (%q, %v)", id, err)
	}
	// Option ID still resolves directly.
	if id, err := resolveImportOption(options, "sw_dup"); err != nil || id != "sw_dup" {
		t.Fatalf("option ID = (%q, %v)", id, err)
	}

	// Label containing " / " resolves when unique, and triggers ambiguity when it collides with a cascading path.
	slashOptions := []importexportbiz.Option{
		{ID: "flat_unique", Label: "UI / UX"},
		{ID: "flat_clash", Label: "A / B"},
		{ID: "p_a", Label: "A"},
		{ID: "c_b", Label: "B", ParentID: "p_a"},
		{ID: "p_dup1", Label: "同组"},
		{ID: "p_dup2", Label: "同组"},
		{ID: "c_dup1", Label: "子项", ParentID: "p_dup1"},
		{ID: "c_dup2", Label: "子项", ParentID: "p_dup2"},
	}
	if id, err := resolveImportOption(slashOptions, "UI / UX"); err != nil || id != "flat_unique" {
		t.Fatalf("unique slash label = (%q, %v), want flat_unique", id, err)
	}
	if _, err := resolveImportOption(slashOptions, "A / B"); !errs.HasCode(err, "ambiguous_field_option") {
		t.Fatalf("colliding slash label vs path = %v, want ambiguous_field_option", err)
	}
	if _, err := resolveImportOption(slashOptions, "同组 / 子项"); !errs.HasCode(err, "ambiguous_field_option") {
		t.Fatalf("duplicate cascading path = %v, want ambiguous_field_option", err)
	}

	// Spreadsheet template dropdown offers selectable leaf options only, using unambiguous paths or IDs.
	dropdownOptions := []importexportbiz.Option{
		{ID: "r_ok", Label: "硬件"},
		{ID: "leaf_ok", Label: "芯片", ParentID: "r_ok"},
		{ID: "leaf_off", Label: "已停用", ParentID: "r_ok", Disabled: true},
		{ID: "r_off", Label: "停用分支", Disabled: true},
		{ID: "desc_off", Label: "停用后代", ParentID: "r_off"},
		{ID: "flat_clash", Label: "硬件 / 冲突"},
		{ID: "leaf_clash", Label: "冲突", ParentID: "r_ok"},
	}
	gotDropdown := templateOptionDropdownValues(dropdownOptions)
	wantDropdown := []string{"硬件 / 芯片", "flat_clash", "leaf_clash"}
	if len(gotDropdown) != len(wantDropdown) {
		t.Fatalf("template dropdown = %v, want %v", gotDropdown, wantDropdown)
	}
	for i := range wantDropdown {
		if gotDropdown[i] != wantDropdown[i] {
			t.Fatalf("template dropdown[%d] = %q, want %q (all=%v)", i, gotDropdown[i], wantDropdown[i], gotDropdown)
		}
	}
}

func TestRecordImportUpdateValueParsingAndHashCompatibility(t *testing.T) {
	fieldRange := Field{
		ID: "window", Name: "窗口期", Kind: "date_range",
		ValidateValue: func(json.RawMessage) error { return nil },
	}
	// Partial date_range is rejected in create mode and parsed in update mode so existing parts are kept.
	if _, err := parseImportDateRange(fieldRange, "2026-04-01 ~", false, false); err == nil {
		t.Fatal("expected partial date_range to fail in create mode")
	}
	partial, err := parseImportDateRange(fieldRange, "2026-04-01 ~", false, true)
	if err != nil || string(partial) != `{"startDate":"2026-04-01","endDate":""}` {
		t.Fatalf("partial update date_range = %s, %v", partial, err)
	}

	// Display code normalizes surrounding spaces and case in update mode.
	schema := recordImportSchemaContext{
		mode:      importexportbiz.RecordImportModeUpdate,
		cellRules: testCellRules(),
		typeID:    "bug",
		byID:      make(map[string]recordImportTarget),
		byName:    make(map[string][]recordImportTarget),
	}
	schema.addTarget(recordImportTarget{ID: importexportbiz.ImportColCode, Name: "展示编号", Category: "identifier", FieldKind: "identifier", Writable: true})
	cols := []importexportbiz.RecordImportColumn{{Index: 0, RawHeader: "__code", Target: importexportbiz.ImportColCode, Status: "matched"}}
	parsed := parseImportRow(schema, cols, newRecordImportMemberDirectory(), 3, []string{"  bug-42  "})
	if len(parsed.errors) != 0 || parsed.updateInput.DisplayCode != "BUG-42" {
		t.Fatalf("expected trimmed uppercase code BUG-42, got code=%q errs=%+v", parsed.updateInput.DisplayCode, parsed.errors)
	}
	parsed = parseImportRow(schema, cols, newRecordImportMemberDirectory(), 3, []string{"BUG-9223372036854775808"})
	if len(parsed.errors) != 1 || parsed.errors[0].Code != "invalid_record_identifier" || parsed.updateInput.DisplayCode != "" {
		t.Fatalf("overflowing display code = %+v", parsed)
	}

	// Create-mode preview hash omits update-only fields and differs from update-mode hash.
	createHash, err := computeRecordImportPreviewHash("t1", "p1", "imp1", importexportbiz.Actor{}, importexportbiz.RecordImportModeCreate, "bug", 1, 1, cols, 1, 1, 0, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	legacyHash, err := computeRecordImportPreviewHash("t1", "p1", "imp1", importexportbiz.Actor{}, "", "bug", 1, 1, cols, 1, 1, 0, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if createHash != legacyHash {
		t.Fatalf("create-mode preview hash drifted from legacy empty mode: %s vs %s", createHash, legacyHash)
	}
	updateHash, err := computeRecordImportPreviewHash("t1", "p1", "imp1", importexportbiz.Actor{}, importexportbiz.RecordImportModeUpdate, "bug", 1, 1, cols, 1, 0, 1, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if updateHash == createHash {
		t.Fatal("update-mode preview hash must differ from create-mode preview hash")
	}
}

func TestUpdatePreservesMatchingExportCells(t *testing.T) {
	schema := minimalImportSchema()
	schema.mode, schema.typeID = importexportbiz.RecordImportModeUpdate, "bug"
	schema.current = &Record{
		TypeID: "bug", Title: "@team",
		Values: map[string]json.RawMessage{
			"note":   json.RawMessage(`"=literal"`),
			"labels": json.RawMessage(`["a|b","c"]`),
			"group":  json.RawMessage(`"leaf"`),
		},
	}
	for _, field := range []Field{
		{ID: "note", Kind: "text"},
		{ID: "labels", Kind: "tags"},
		{ID: "group", Kind: "select", Options: []importexportbiz.Option{
			{ID: "root", Label: "@team"}, {ID: "leaf", Label: "child", ParentID: "root"},
		}},
	} {
		field.ValidateValue = func(json.RawMessage) error { return nil }
		schema.addTarget(recordImportTarget{
			ID: field.ID, Category: "field", FieldKind: field.Kind, Writable: true, Field: &field, Options: field.Options,
		})
	}
	_, _, cols := matchRecordImportHeaders(schema, []string{"__title", "note", "labels", "group"}, nil)
	for _, csv := range []bool{true, false} {
		schema.csv = csv
		prefix := ""
		if csv {
			prefix = "'"
		}
		cells := []string{prefix + "@team", prefix + "=literal", "a|b|c", prefix + "@team / child"}
		parsed := parseImportRow(schema, cols, newRecordImportMemberDirectory(), 2, cells)
		if len(parsed.errors) != 0 || parsed.input.Values != nil || parsed.updateInput.Title == nil || *parsed.updateInput.Title != "@team" {
			t.Fatalf("csv=%v, parsed %+v", csv, parsed)
		}
		for id, want := range schema.current.Values {
			if got := parsed.updateInput.Values[id]; string(got) != string(want) {
				t.Fatalf("csv=%v, %s = %s, want %s", csv, id, got, want)
			}
		}
	}
	schema.csv = true
	schema.current.Title = "@first\r\nsecond"
	schema.current.Values["note"] = json.RawMessage(`"=first\r\nsecond"`)
	multiline := parseImportRow(schema, cols, newRecordImportMemberDirectory(), 2, []string{"'@first\nsecond", "'=first\nsecond"})
	if multiline.updateInput.Title == nil || *multiline.updateInput.Title != schema.current.Title ||
		string(multiline.updateInput.Values["note"]) != string(schema.current.Values["note"]) {
		t.Fatalf("CSV line endings changed: %+v", multiline)
	}
	changed := parseImportRow(schema, cols, newRecordImportMemberDirectory(), 2, []string{"'@other", "'=changed", "a|b"})
	if len(changed.errors) != 0 || changed.updateInput.Title == nil || *changed.updateInput.Title != "'@other" ||
		string(changed.updateInput.Values["note"]) != `"'=changed"` || string(changed.updateInput.Values["labels"]) != `["a","b"]` {
		t.Fatalf("changed cells = %+v", changed)
	}
}

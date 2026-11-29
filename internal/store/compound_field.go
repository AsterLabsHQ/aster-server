package store

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
)

const (
	compoundFieldKind    = "compound"
	maxCompoundChildren  = 16
	maxCompoundFieldRows = 50
)

type CompoundFieldChild struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	HelpText  string          `json:"helpText,omitempty"`
	HelpLinks []FieldHelpLink `json:"helpLinks,omitempty"`
	Kind      string          `json:"kind"`
	Required  bool            `json:"required,omitempty"`
	Options   []Option        `json:"options,omitempty"`
}

func (child CompoundFieldChild) asField() Field {
	return Field{ID: child.ID, Name: child.Name, HelpText: child.HelpText, HelpLinks: child.HelpLinks,
		Kind: child.Kind, Required: child.Required, Options: child.Options}
}

func cloneCompoundChildren(children []CompoundFieldChild) []CompoundFieldChild {
	cloned := slices.Clone(children)
	for i := range cloned {
		cloned[i].Options = slices.Clone(cloned[i].Options)
		cloned[i].HelpLinks = slices.Clone(cloned[i].HelpLinks)
	}
	return cloned
}

func equalCompoundChildren(left, right []CompoundFieldChild) bool {
	return slices.EqualFunc(left, right, func(a, b CompoundFieldChild) bool {
		return a.ID == b.ID && a.Name == b.Name && a.HelpText == b.HelpText && slices.Equal(a.HelpLinks, b.HelpLinks) &&
			a.Kind == b.Kind && a.Required == b.Required && slices.Equal(a.Options, b.Options)
	})
}

func compoundChildrenHaveHelp(children []CompoundFieldChild) bool {
	return slices.ContainsFunc(children, func(child CompoundFieldChild) bool { return child.HelpText != "" || len(child.HelpLinks) != 0 })
}

func redactCompoundChildHelp(children []CompoundFieldChild) []CompoundFieldChild {
	if !compoundChildrenHaveHelp(children) {
		return children
	}
	children = slices.Clone(children)
	for i := range children {
		children[i].HelpText = ""
		children[i].HelpLinks = nil
	}
	return children
}

func normalizeCompoundField(field *Field) error {
	if field.Kind != compoundFieldKind {
		if len(field.Children) != 0 || field.CompoundLayout != "" {
			return invalid("invalid_compound_field", "只有复合字段可配置子字段和布局")
		}
		return nil
	}
	if field.CompoundLayout == "" {
		field.CompoundLayout = "list"
	}
	if field.CompoundLayout != "list" && field.CompoundLayout != "form" {
		return invalid("invalid_compound_field", "复合字段布局须为列表或表单")
	}
	if len(field.Children) == 0 || len(field.Children) > maxCompoundChildren {
		return invalid("invalid_compound_field", "复合字段须配置 1 至 16 个子字段")
	}
	seen := make(map[string]bool, len(field.Children))
	for i := range field.Children {
		child := &field.Children[i]
		child.Name = strings.TrimSpace(child.Name)
		if !configIdentifier.MatchString(child.ID) || seen[child.ID] || !configText(child.Name, 120) {
			return invalid("invalid_compound_field", "复合字段的子字段标识和名称必须有效，且标识不能重复")
		}
		if err := normalizeFieldHelpText(&child.HelpText); err != nil {
			return err
		}
		helpLinks, err := normalizeFieldHelpLinks(child.HelpLinks)
		if err != nil {
			return err
		}
		child.HelpLinks = helpLinks
		seen[child.ID] = true
		if child.Kind == compoundFieldKind || child.Kind == attachmentFieldKind || child.Kind == formulaFieldKind {
			return invalid("invalid_compound_field", "复合字段的子字段暂不支持复合、附件或公式类型")
		}
		if err := normalizeFieldKindOptions(child.Kind, child.Options); err != nil {
			return err
		}
	}
	return nil
}

func parseCompoundFieldRows(value json.RawMessage) ([]map[string]json.RawMessage, error) {
	invalidRows := invalid("invalid_field_value", "复合字段须为最多 50 个非空对象的数组，每行子字段标识不能重复")
	var rows []json.RawMessage
	if !validFieldJSON(value) || json.Unmarshal(value, &rows) != nil || rows == nil || len(rows) > maxCompoundFieldRows {
		return nil, invalidRows
	}
	result := make([]map[string]json.RawMessage, len(rows))
	for i, row := range rows {
		decoder := json.NewDecoder(bytes.NewReader(row))
		if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
			return nil, invalidRows
		}
		cells := make(map[string]json.RawMessage)
		for decoder.More() {
			key, err := decoder.Token()
			id, ok := key.(string)
			if err != nil || !ok || cells[id] != nil || len(cells) == maxCompoundChildren {
				return nil, invalidRows
			}
			var cell json.RawMessage
			if err := decoder.Decode(&cell); err != nil || recordValueCleared(cell) {
				return nil, invalid("invalid_field_value", "复合字段单元格不能为空值，可省略可选子字段")
			}
			cells[id] = cell
		}
		if len(cells) == 0 {
			return nil, invalidRows
		}
		result[i] = cells
	}
	return result, nil
}

func validateCompoundFieldValue(field Field, value json.RawMessage) error {
	rows, err := parseCompoundFieldRows(value)
	if err != nil {
		return err
	}
	if field.Required && len(rows) == 0 {
		return invalid("required_field", "复合必填字段至少需要一行")
	}
	for _, row := range rows {
		known := 0
		for _, child := range field.Children {
			cell, provided := row[child.ID]
			if !provided {
				if child.Required {
					return invalid("required_field", "复合字段的每一行均须填写全部必填子字段")
				}
				continue
			}
			known++
			if err := validateSnapshotFieldValue(child.asField(), cell); err != nil {
				return err
			}
		}
		if known != len(row) {
			return invalid("invalid_field_value", "复合字段包含未定义的子字段")
		}
	}
	return nil
}

type compoundMemberReference struct {
	childID  string
	memberID string
}

func compoundFieldMemberCounts(field Field, value json.RawMessage) map[compoundMemberReference]int {
	if !slices.ContainsFunc(field.Children, func(child CompoundFieldChild) bool { return isMemberField(child.Kind) }) {
		return nil
	}
	rows, err := parseCompoundFieldRows(value)
	if err != nil {
		return nil
	}
	var members map[compoundMemberReference]int
	for _, row := range rows {
		for _, child := range field.Children {
			for _, id := range memberFieldValues(child.asField(), row[child.ID]) {
				if members == nil {
					members = make(map[compoundMemberReference]int)
				}
				members[compoundMemberReference{childID: child.ID, memberID: id}]++
			}
		}
	}
	return members
}

func fieldValueReferencesMembers(field Field, value json.RawMessage) bool {
	return isMemberField(field.Kind) || field.Kind == compoundFieldKind && len(compoundFieldMemberCounts(field, value)) != 0
}

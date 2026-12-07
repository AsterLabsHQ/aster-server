package store

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxRelatedViewNameRunes = 120

func invalidRelatedViewNameTemplate(message string) error {
	return invalid("invalid_project_related_view_name_template", message)
}

func validRelatedViewNameText(text string) bool {
	return text != "" && utf8.ValidString(text) && utf8.RuneCountInString(text) <= maxRelatedViewNameRunes &&
		!strings.ContainsFunc(text, func(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' })
}

func validateRelatedViewNameTemplate(parts []ProjectRelatedViewNamePart) error {
	if parts == nil {
		return nil
	}
	if len(parts) == 0 || len(parts) > 12 {
		return invalidRelatedViewNameTemplate("名称模板须包含 1 至 12 个片段")
	}
	var hasReference bool
	for _, part := range parts {
		switch {
		case validRelatedViewNameText(part.Text) && !part.RecordTitle && part.FieldID == "":
		case part.Text == "" && part.RecordTitle && part.FieldID == "":
			hasReference = true
		case part.Text == "" && !part.RecordTitle && configIdentifier.MatchString(part.FieldID):
			hasReference = true
		default:
			return invalidRelatedViewNameTemplate("每个名称片段须指定有效的固定文本、当前工作项标题或当前工作项字段")
		}
	}
	if !hasReference {
		return invalidRelatedViewNameTemplate("名称模板须至少引用当前工作项标题或一个字段")
	}
	return nil
}

func supportsRelatedViewNameField(kind string) bool {
	return supportsRelatedViewAnchorKind(kind) || kind == "select" || kind == "multi_select"
}

func resolveRelatedViewName(view ProjectDetailRelatedView, title string, fieldValue func(string) string) string {
	if len(view.NameTemplate) == 0 {
		return view.Name
	}
	var name strings.Builder
	for _, part := range view.NameTemplate {
		if part.Text != "" {
			name.WriteString(part.Text)
			continue
		}
		value := title
		if !part.RecordTitle {
			value = fieldValue(part.FieldID)
		}
		if !validRelatedViewNameText(value) || strings.TrimSpace(value) == "" {
			return view.Name
		}
		name.WriteString(value)
	}
	if !validRelatedViewNameText(name.String()) {
		return view.Name
	}
	return name.String()
}

func relatedViewNameFieldValue(field Field, raw json.RawMessage) string {
	if !supportsRelatedViewNameField(field.Kind) || len(raw) == 0 || recordValueCleared(raw) {
		return ""
	}
	if _, err := validateFieldValue(field, raw); err != nil {
		return ""
	}
	switch field.Kind {
	case "text", "date", "url":
		var value string
		_ = json.Unmarshal(raw, &value)
		return value
	case "select", "multi_select":
		ids := choiceFieldOptions(field, raw)
		labels := make([]string, 0, len(ids))
		for _, id := range ids {
			index := slices.IndexFunc(field.Options, func(option Option) bool { return option.ID == id })
			if index < 0 || strings.TrimSpace(field.Options[index].Label) == "" {
				return ""
			}
			labels = append(labels, field.Options[index].Label)
		}
		return strings.Join(labels, ", ")
	case "percentage":
		return strings.TrimSpace(string(raw)) + "%"
	case "number", "boolean":
		return strings.TrimSpace(string(raw))
	default:
		return ""
	}
}

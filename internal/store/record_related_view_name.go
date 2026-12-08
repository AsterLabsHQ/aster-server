package store

import (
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

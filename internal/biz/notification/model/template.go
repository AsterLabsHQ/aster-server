package model

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

var fieldIdentifier = validate.ConfigIdentifierPattern

func invalidTemplate(message string) error {
	return errs.Invalid("invalid_automation_definition", message)
}

type NotificationTemplate struct {
	Title      string                      `json:"title"`
	Paragraphs []string                    `json:"paragraphs,omitempty"`
	Fields     []NotificationTemplateField `json:"fields,omitempty"`
}

type NotificationTemplateField struct {
	Label   string `json:"label"`
	FieldID string `json:"fieldId"`
}

type TemplatePart struct {
	Text      string
	Reference string
}

func ParseTemplateText(value string) ([]TemplatePart, error) {
	var parts []TemplatePart
	for value != "" {
		before, after, found := strings.Cut(value, "{{")
		if strings.Contains(before, "}}") {
			return nil, invalidTemplate("通知模板引用需要成对的双花括号")
		}
		if before != "" {
			parts = append(parts, TemplatePart{Text: before})
		}
		if !found {
			break
		}
		reference, remaining, closed := strings.Cut(after, "}}")
		if !closed || !validNotificationReference(reference) {
			return nil, invalidTemplate("通知模板包含无效的引用")
		}
		parts = append(parts, TemplatePart{Reference: reference})
		value = remaining
	}
	return parts, nil
}

func validNotificationReference(reference string) bool {
	switch reference {
	case "workItem.title", "workItem.number", "workItem.type", "workItem.status",
		"node", "project.name", "rule.name", "triggerActor":
		return true
	default:
		id, found := strings.CutPrefix(reference, "field.")
		return found && fieldIdentifier.MatchString(id)
	}
}

func (template *NotificationTemplate) FieldIDs() []string {
	if template == nil {
		return nil
	}
	found := make(map[string]bool)
	for _, field := range template.Fields {
		found[field.FieldID] = true
	}
	for _, text := range append([]string{template.Title}, template.Paragraphs...) {
		parts, _ := ParseTemplateText(text)
		for _, part := range parts {
			if id, field := strings.CutPrefix(part.Reference, "field."); field {
				found[id] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(found))
}

func (template NotificationTemplate) Render(resolve func(string) string, link *NotificationLink) (Content, error) {
	result := Content{Link: link}
	renderText := func(text string) (string, error) {
		parts, err := ParseTemplateText(text)
		if err != nil {
			return "", err
		}
		var rendered strings.Builder
		for _, part := range parts {
			if part.Reference != "" {
				rendered.WriteString(resolve(part.Reference))
			} else {
				rendered.WriteString(part.Text)
			}
		}
		return rendered.String(), nil
	}
	var err error
	result.Title, err = renderText(template.Title)
	if err != nil {
		return Content{}, err
	}
	for _, paragraph := range template.Paragraphs {
		rendered, err := renderText(paragraph)
		if err != nil {
			return Content{}, err
		}
		result.Paragraphs = append(result.Paragraphs, rendered)
	}
	for _, field := range template.Fields {
		result.Fields = append(result.Fields, NotificationContentField{Label: field.Label, Value: resolve("field." + field.FieldID)})
	}
	return result, nil
}

func FieldText(value json.RawMessage) string {
	if len(value) == 0 || string(value) == "null" {
		return ""
	}
	var literal string
	if json.Unmarshal(value, &literal) == nil {
		return literal
	}
	return string(value)
}

// Normalized copies authored text before normalization.
func (template *NotificationTemplate) Normalized() *NotificationTemplate {
	if template == nil {
		return nil
	}
	result := NotificationTemplate{
		Title:      strings.TrimSpace(template.Title),
		Paragraphs: slices.Clone(template.Paragraphs),
		Fields:     slices.Clone(template.Fields),
	}
	for i := range result.Paragraphs {
		result.Paragraphs[i] = strings.TrimSpace(result.Paragraphs[i])
	}
	for i := range result.Fields {
		result.Fields[i].Label = strings.TrimSpace(result.Fields[i].Label)
	}
	return &result
}

// RewriteFields copies the template and maps field references through rewrite.
func (template *NotificationTemplate) RewriteFields(rewrite func(string) string) *NotificationTemplate {
	if template == nil {
		return nil
	}
	result := template.Normalized()
	rewriteText := func(text string) string {
		parts, err := ParseTemplateText(text)
		if err != nil {
			return text
		}
		var rewritten strings.Builder
		for _, part := range parts {
			if part.Reference == "" {
				rewritten.WriteString(part.Text)
				continue
			}
			ref := part.Reference
			if id, field := strings.CutPrefix(ref, "field."); field {
				ref = "field." + rewrite(id)
			}
			rewritten.WriteString("{{" + ref + "}}")
		}
		return rewritten.String()
	}
	result.Title = rewriteText(result.Title)
	for i := range result.Paragraphs {
		result.Paragraphs[i] = rewriteText(result.Paragraphs[i])
	}
	for i := range result.Fields {
		result.Fields[i].FieldID = rewrite(result.Fields[i].FieldID)
	}
	return result
}

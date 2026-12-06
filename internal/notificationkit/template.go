package notificationkit

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"

	"ones.local/backend/internal/platform/errs"
)

var fieldIdentifier = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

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

func (template NotificationTemplate) Render(resolve func(string) string, link *NotificationLink) (ChannelContent, error) {
	result := ChannelContent{Link: link}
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
		return ChannelContent{}, err
	}
	for _, paragraph := range template.Paragraphs {
		rendered, err := renderText(paragraph)
		if err != nil {
			return ChannelContent{}, err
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

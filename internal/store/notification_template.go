package store

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	MaxNotificationTemplateCharacters = 500
	MaxNotificationTemplateReferences = 20
	MaxNotificationTemplateParagraphs = 20
	notificationMaskedValue           = "***"
)

// NotificationTemplate keeps authored text and referenced fields separate.
// Delivery channels share this shape and apply their own visibility policy.
type NotificationTemplate struct {
	Title      string                      `json:"title"`
	Paragraphs []string                    `json:"paragraphs,omitempty"`
	Fields     []NotificationTemplateField `json:"fields,omitempty"`
}

type NotificationTemplateField struct {
	Label   string `json:"label"`
	FieldID string `json:"fieldId"`
}

type NotificationContent struct {
	Title          string                     `json:"title"`
	Paragraphs     []string                   `json:"paragraphs,omitempty"`
	Fields         []NotificationContentField `json:"fields,omitempty"`
	Link           *NotificationLink          `json:"link,omitempty"`
	Actions        []NotificationAction       `json:"actions,omitempty"`
	MetricDigest   *MetricDigestContent       `json:"metricDigest,omitempty"`
	DigestURL      string                     `json:"digestUrl,omitempty"`
	ErrorReportURL string                     `json:"errorReportUrl,omitempty"`
}

type NotificationContentField struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type NotificationLink struct {
	ProjectID   string `json:"projectId"`
	WorkItemID  string `json:"workItemId"`
	URL         string `json:"url,omitempty"`
	NodeID      string `json:"nodeId,omitempty"`
	NodeAttempt int    `json:"nodeAttempt,omitempty"`
	CommentID   string `json:"commentId,omitempty"`
	Archived    bool   `json:"archived,omitempty"`
	RecycleBin  bool   `json:"recycleBin,omitempty"`
}

// Clone before normalization so rule creation cannot mutate the caller's template.
func (template *NotificationTemplate) normalized() *NotificationTemplate {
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

// ValidateNotificationTemplate checks the authored shape. The store also
// validates field references against the selected work-item type.
func ValidateNotificationTemplate(template *NotificationTemplate) error {
	return validateNotificationTemplate(template.normalized(), nil, false)
}

type notificationTemplatePart struct {
	text      string
	reference string
}

func parseNotificationTemplateText(value string) ([]notificationTemplatePart, error) {
	var parts []notificationTemplatePart
	for value != "" {
		before, after, found := strings.Cut(value, "{{")
		if strings.Contains(before, "}}") {
			return nil, invalidAutomationDefinition("通知模板引用需要成对的双花括号")
		}
		if before != "" {
			parts = append(parts, notificationTemplatePart{text: before})
		}
		if !found {
			break
		}
		reference, remaining, closed := strings.Cut(after, "}}")
		if !closed || !validNotificationReference(reference) {
			return nil, invalidAutomationDefinition("通知模板包含无效的引用")
		}
		parts = append(parts, notificationTemplatePart{reference: reference})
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
		return found && configIdentifier.MatchString(id)
	}
}

func (template *NotificationTemplate) fieldIDs() []string {
	if template == nil {
		return nil
	}
	found := make(map[string]bool)
	for _, field := range template.Fields {
		found[field.FieldID] = true
	}
	for _, text := range append([]string{template.Title}, template.Paragraphs...) {
		parts, _ := parseNotificationTemplateText(text)
		for _, part := range parts {
			if id, field := strings.CutPrefix(part.reference, "field."); field {
				found[id] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(found))
}

func (template *NotificationTemplate) rewriteFields(rewrite func(string) string) *NotificationTemplate {
	if template == nil {
		return nil
	}
	result := template.normalized()
	rewriteText := func(text string) string {
		parts, err := parseNotificationTemplateText(text)
		if err != nil {
			return text
		}
		var rewritten strings.Builder
		for _, part := range parts {
			if part.reference == "" {
				rewritten.WriteString(part.text)
				continue
			}
			ref := part.reference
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

func validateNotificationTemplate(template *NotificationTemplate, fields []Field, checkReferences bool) error {
	if template == nil || !configText(template.Title, MaxNotificationTemplateCharacters) ||
		len(template.Paragraphs) > MaxNotificationTemplateParagraphs || len(template.Fields) > MaxNotificationTemplateReferences {
		return invalidAutomationDefinition("通知模板须填写标题，并遵守段落和字段数量上限")
	}
	var characters int
	references := len(template.Fields)
	checkField := func(id string) error {
		if !configIdentifier.MatchString(id) {
			return invalidAutomationDefinition("通知模板字段标识无效")
		}
		if checkReferences && !slices.ContainsFunc(fields, func(field Field) bool { return field.ID == id }) {
			return invalidAutomationDefinition("通知模板引用的字段未绑定到触发工作项类型")
		}
		return nil
	}
	for _, value := range append([]string{template.Title}, template.Paragraphs...) {
		if !utf8.ValidString(value) || !configText(value, MaxNotificationTemplateCharacters) {
			return invalidAutomationDefinition("通知模板标题和段落须为有效的非空文本")
		}
		characters += utf8.RuneCountInString(value)
		parts, err := parseNotificationTemplateText(value)
		if err != nil {
			return err
		}
		for _, part := range parts {
			if part.reference == "" {
				continue
			}
			references++
			if id, field := strings.CutPrefix(part.reference, "field."); field {
				if err := checkField(id); err != nil {
					return err
				}
			}
		}
	}
	for _, field := range template.Fields {
		if !utf8.ValidString(field.Label) || !configText(field.Label, MaxNotificationTemplateCharacters) {
			return invalidAutomationDefinition("通知模板字段须填写有效标签")
		}
		characters += utf8.RuneCountInString(field.Label) + utf8.RuneCountInString(field.FieldID)
		if err := checkField(field.FieldID); err != nil {
			return err
		}
	}
	if characters > MaxNotificationTemplateCharacters || references > MaxNotificationTemplateReferences {
		return invalidAutomationDefinition("通知模板限 500 字和 20 个引用")
	}
	return nil
}

func (template NotificationTemplate) render(resolve func(string) string, link *NotificationLink) (NotificationContent, error) {
	result := NotificationContent{Link: link}
	renderText := func(text string) (string, error) {
		parts, err := parseNotificationTemplateText(text)
		if err != nil {
			return "", err
		}
		var rendered strings.Builder
		for _, part := range parts {
			if part.reference != "" {
				rendered.WriteString(resolve(part.reference))
			} else {
				rendered.WriteString(part.text)
			}
		}
		return rendered.String(), nil
	}
	var err error
	result.Title, err = renderText(template.Title)
	if err != nil {
		return NotificationContent{}, err
	}
	for _, paragraph := range template.Paragraphs {
		rendered, err := renderText(paragraph)
		if err != nil {
			return NotificationContent{}, err
		}
		result.Paragraphs = append(result.Paragraphs, rendered)
	}
	for _, field := range template.Fields {
		result.Fields = append(result.Fields, NotificationContentField{Label: field.Label, Value: resolve("field." + field.FieldID)})
	}
	return result, nil
}

func notificationFieldText(value json.RawMessage) string {
	if len(value) == 0 || string(value) == "null" {
		return ""
	}
	var literal string
	if json.Unmarshal(value, &literal) == nil {
		return literal
	}
	return string(value)
}

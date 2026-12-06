package store

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"ones.local/backend/internal/notificationkit"
)

const (
	MaxNotificationTemplateCharacters = 500
	MaxNotificationTemplateReferences = 20
	MaxNotificationTemplateParagraphs = 20
	notificationMaskedValue           = "***"
)

// NotificationTemplate keeps authored text and referenced fields separate.
// Delivery channels share this shape and apply their own visibility policy.
type NotificationTemplate notificationkit.NotificationTemplate
type NotificationTemplateField = notificationkit.NotificationTemplateField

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

type NotificationContentField = notificationkit.NotificationContentField
type NotificationLink = notificationkit.NotificationLink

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

func (template *NotificationTemplate) fieldIDs() []string {
	return (*notificationkit.NotificationTemplate)(template).FieldIDs()
}

func (template *NotificationTemplate) rewriteFields(rewrite func(string) string) *NotificationTemplate {
	if template == nil {
		return nil
	}
	result := template.normalized()
	rewriteText := func(text string) string {
		parts, err := notificationkit.ParseTemplateText(text)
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
		parts, err := notificationkit.ParseTemplateText(value)
		if err != nil {
			return err
		}
		for _, part := range parts {
			if part.Reference == "" {
				continue
			}
			references++
			if id, field := strings.CutPrefix(part.Reference, "field."); field {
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
	content, err := notificationkit.NotificationTemplate(template).Render(resolve, link)
	return NotificationContent{Title: content.Title, Paragraphs: content.Paragraphs, Fields: content.Fields, Link: content.Link}, err
}

func notificationFieldText(value json.RawMessage) string { return notificationkit.FieldText(value) }

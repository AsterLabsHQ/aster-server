package store

import (
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/definitionkit/configengine"
)

func TestNotificationTemplateValidationAndFieldMapping(t *testing.T) {
	template := &NotificationTemplate{
		Title:      "{{project.name}} {{field.old}}",
		Paragraphs: []string{"{{rule.name}} {{field.old}}", "节点：{{node}}"},
		Fields:     []NotificationTemplateField{{Label: "次要", FieldID: "other"}},
	}
	if err := configengine.ValidateNotificationTemplate(template.Normalized(), nil, false); err != nil {
		t.Fatalf("valid template: %v", err)
	}
	if ids := template.FieldIDs(); !slices.Equal(ids, []string{"old", "other"}) {
		t.Fatalf("wrong template field dependencies: %v", ids)
	}
	mapped := template.RewriteFields(func(id string) string { return "copy-" + id })
	if mapped.Title != "{{project.name}} {{field.copy-old}}" || mapped.Paragraphs[0] != "{{rule.name}} {{field.copy-old}}" ||
		mapped.Paragraphs[1] != template.Paragraphs[1] || mapped.Fields[0].FieldID != "copy-other" ||
		template.Fields[0].FieldID != "other" || template.Paragraphs[0] != "{{rule.name}} {{field.old}}" {
		t.Fatalf("remapping failed or mutated original: mapped=%+v original=%+v", mapped, template)
	}
	for _, invalid := range []*NotificationTemplate{
		nil, {Title: " "}, {Title: "{{unknown}}"}, {Title: "{{field.completed"}, {Title: "extra }}"},
		{Title: strings.Repeat("字", configengine.MaxNotificationTemplateCharacters+1)},
		{Title: strings.Repeat("{{node}}", configengine.MaxNotificationTemplateReferences+1)},
		{Title: "valid", Paragraphs: []string{" "}},
		{Title: "valid", Fields: []NotificationTemplateField{{Label: "Invalid field", FieldID: "not a field"}}},
	} {
		if err := configengine.ValidateNotificationTemplate(invalid.Normalized(), nil, false); err == nil {
			t.Errorf("invalid notification template passed: %+v", invalid)
		}
	}
}

package configengine

import (
	"slices"
	"strings"
	"testing"

	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

func TestNotificationTemplateValidationAndFieldMapping(t *testing.T) {
	template := &notificationmodel.NotificationTemplate{
		Title:      "{{project.name}} {{field.old}}",
		Paragraphs: []string{"{{rule.name}} {{field.old}}", "节点：{{node}}"},
		Fields:     []notificationmodel.NotificationTemplateField{{Label: "次要", FieldID: "other"}},
	}
	if err := ValidateNotificationTemplate(template.Normalized(), nil, false); err != nil {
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
	for _, invalid := range []*notificationmodel.NotificationTemplate{
		nil, {Title: " "}, {Title: "{{unknown}}"}, {Title: "{{field.completed"}, {Title: "extra }}"},
		{Title: strings.Repeat("字", MaxNotificationTemplateCharacters+1)},
		{Title: strings.Repeat("{{node}}", MaxNotificationTemplateReferences+1)},
		{Title: "valid", Paragraphs: []string{" "}},
		{Title: "valid", Fields: []notificationmodel.NotificationTemplateField{{Label: "Invalid field", FieldID: "not a field"}}},
	} {
		if err := ValidateNotificationTemplate(invalid.Normalized(), nil, false); err == nil {
			t.Errorf("invalid notification template passed: %+v", invalid)
		}
	}
}

package model

import (
	"errors"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

const MaxAutomationTemplates = 80

var identifier = validate.ConfigIdentifierPattern

func ValidIdentifier(value string) bool {
	return identifier.MatchString(value)
}

func ValidName(value string, max int) bool {
	return strings.TrimSpace(value) != "" && !strings.ContainsRune(value, 0) && utf8.RuneCountInString(value) <= max
}

// NormalizeAutomationTemplates applies the shared template constraints and rule shape validation.
func NormalizeAutomationTemplates(templates []AutomationTemplate, validate func(AutomationTrigger, string, []AutomationCondition, []AutomationAction) error) error {
	if len(templates) > MaxAutomationTemplates {
		return errs.Invalid("invalid_automation_template", "配置最多可包含 80 条自动化规则预设")
	}
	seen := make(map[string]bool, len(templates))
	for i := range templates {
		if err := NormalizeAutomationTemplate(&templates[i], seen, validate); err != nil {
			return err
		}
	}
	return nil
}

func NormalizeAutomationTemplate(preset *AutomationTemplate, seen map[string]bool, validate func(AutomationTrigger, string, []AutomationCondition, []AutomationAction) error) error {
	preset.Name = strings.TrimSpace(preset.Name)
	if !ValidIdentifier(preset.ID) || !ValidName(preset.Name, 120) || seen[preset.ID] {
		return errs.Invalid("invalid_automation_template", "自动化规则预设须填写有效的唯一标识与名称")
	}
	seen[preset.ID] = true
	conditionMatch, err := NormalizeConditionMatch(preset.ConditionMatch)
	if err != nil {
		return TemplateError(preset.ID, err)
	}
	preset.Conditions = NormalizeConditions(preset.Conditions)
	if preset.Trigger.Deadline != nil && preset.Trigger.Deadline.Recurrence != nil && preset.Trigger.Deadline.Recurrence.StopWhen != nil {
		deadline := *preset.Trigger.Deadline
		recurrence := *deadline.Recurrence
		recurrence.StopWhen = NormalizeConditions(recurrence.StopWhen)
		deadline.Recurrence = &recurrence
		preset.Trigger.Deadline = &deadline
	}
	// Allow idempotent re-normalization of a stored single-step template where both action and actions[0] match.
	legacyAction := preset.Action
	if len(preset.Actions) == 1 && !legacyAction.IsZero() && reflect.DeepEqual(legacyAction, preset.Actions[0]) {
		legacyAction = AutomationAction{}
	}
	actions, _, err := ResolveAutomationActions(legacyAction, preset.Actions)
	if err != nil {
		return TemplateError(preset.ID, err)
	}
	for i := range actions {
		if actions[i].Kind == "send_channel_message" {
			return errs.Invalid("invalid_automation_template", "外部通知渠道归属空间，须在项目规则中选择")
		}
		if actions[i].Kind == "send_metric_digest" {
			return errs.Invalid("invalid_automation_template", "度量摘要引用已保存图表和发送目标，须在项目规则中配置")
		}
		actions[i].Normalize()
	}
	if conditionMatch == ConditionMatchAny {
		preset.ConditionMatch = ConditionMatchAny
	} else {
		preset.ConditionMatch = ""
	}
	preset.Actions = actions
	if len(actions) == 1 {
		preset.Action = actions[0]
	} else {
		preset.Action = AutomationAction{}
	}
	if err := validate(preset.Trigger, conditionMatch, preset.Conditions, actions); err != nil {
		return TemplateError(preset.ID, err)
	}
	preset.Trigger.NormalizeSelectors()
	return nil
}

func TemplateError(id string, err error) error {
	var problem *errs.Error
	if errors.As(err, &problem) {
		return &errs.Error{Code: problem.Code, Status: problem.Status, Message: "自动化规则预设 " + id + "：" + problem.Message}
	}
	return err
}

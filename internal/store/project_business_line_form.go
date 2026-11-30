package store

import (
	"encoding/json"
	"slices"
)

const (
	projectBusinessLineCreateOptional = "optional"
	projectBusinessLineCreateRequired = "required"
	projectBusinessLineCreateHidden   = "hidden"
)

type ProjectBusinessLineForm struct {
	CreateMode        string                `json:"createMode"`
	RequiredWhen      *ProjectFormCondition `json:"requiredWhen,omitempty"`
	DefaultRoutingKey string                `json:"defaultRoutingKey,omitempty"`
}

func (policy *ProjectBusinessLineForm) required(values map[string]json.RawMessage) bool {
	if policy == nil {
		return false
	}
	return policy.CreateMode == projectBusinessLineCreateRequired ||
		(policy.CreateMode == projectBusinessLineCreateOptional && projectFormConditionMatches(policy.RequiredWhen, values))
}

func normalizeProjectBusinessLineForm(policy *ProjectBusinessLineForm) error {
	if policy == nil {
		return nil
	}
	switch policy.CreateMode {
	case projectBusinessLineCreateOptional, projectBusinessLineCreateRequired, projectBusinessLineCreateHidden:
	default:
		return invalid("invalid_business_line_form", "请选择业务线的创建方式")
	}
	if policy.DefaultRoutingKey != "" && !configIdentifier.MatchString(policy.DefaultRoutingKey) {
		return invalid("invalid_business_line_form", "请提供有效的业务线默认路由键")
	}
	if policy.RequiredWhen == nil {
		return nil
	}
	if policy.CreateMode != projectBusinessLineCreateOptional {
		return invalid("invalid_business_line_form", "仅可选业务线支持按条件必填")
	}
	conditions := []ProjectFormCondition{*policy.RequiredWhen}
	if err := normalizeRuleFieldConditions(conditions, "invalid_business_line_form_condition", "业务线条件必填须使用有效的单选选项标识"); err != nil {
		return err
	}
	policy.RequiredWhen = &conditions[0]
	return nil
}

func rewriteProjectBusinessLineForm(policy *ProjectBusinessLineForm, rewrite func(kind, id string) string) *ProjectBusinessLineForm {
	if policy == nil {
		return nil
	}
	result := *policy
	if policy.RequiredWhen != nil {
		condition := *policy.RequiredWhen
		condition.FieldID = rewrite(projectDefinitionField, condition.FieldID)
		condition.Equals = slices.Clone(condition.Equals)
		result.RequiredWhen = &condition
	}
	return &result
}

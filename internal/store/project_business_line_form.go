package store

import (
	"encoding/json"
	"slices"
)

const (
	projectBusinessLineCreateOptional = "optional"
	projectBusinessLineCreateRequired = "required"
)

func requireCreateBusinessLine(policy *ProjectBusinessLineForm, values map[string]json.RawMessage) error {
	if projectBusinessLineFormRequired(policy, values) {
		return invalid("business_line_required", "请填写业务线")
	}
	return nil
}

func generatedRecordNeedsBusinessLine(policy *ProjectBusinessLineForm, values map[string]json.RawMessage, runtimeFields []string) bool {
	return policy != nil && policy.DefaultRoutingKey == "" &&
		(requireCreateBusinessLine(policy, values) != nil ||
			(policy.RequiredWhen != nil && slices.Contains(runtimeFields, policy.RequiredWhen.FieldID)))
}

func generatedBusinessLineRoutingKey(kind ProjectWorkItemType) string {
	if kind.BusinessLineForm != nil {
		return kind.BusinessLineForm.DefaultRoutingKey
	}
	return ""
}

func projectBusinessLineFormRequired(policy *ProjectBusinessLineForm, values map[string]json.RawMessage) bool {
	if policy == nil {
		return false
	}
	return policy.CreateMode == projectBusinessLineCreateRequired ||
		(policy.CreateMode == projectBusinessLineCreateOptional && projectFormConditionMatches(policy.RequiredWhen, values))
}

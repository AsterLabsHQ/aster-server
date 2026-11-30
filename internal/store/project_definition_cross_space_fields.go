package store

import (
	"slices"
	"strings"
)

const (
	maxCrossSpaceFieldsPerType = 40
	crossSpaceFieldCreate      = "create"
	crossSpaceFieldDetail      = "detail"
)

type ProjectCrossSpaceFieldDefinition struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Contexts         []string `json:"contexts"`
	RequiredOnCreate bool     `json:"requiredOnCreate,omitempty"`
	WorkflowIDs      []string `json:"workflowIds,omitempty"`
}

func (field ProjectCrossSpaceFieldDefinition) applies(formContext, workflowID string) bool {
	return slices.Contains(field.Contexts, formContext) &&
		(len(field.WorkflowIDs) == 0 || slices.Contains(field.WorkflowIDs, workflowID))
}

func normalizeProjectCrossSpaceFields(fields []ProjectCrossSpaceFieldDefinition) error {
	if len(fields) > maxCrossSpaceFieldsPerType {
		return invalid("cross_space_field_limit", "每个工作项类型最多配置 40 个跨空间关联字段")
	}
	ids := make(map[string]bool, len(fields))
	for i := range fields {
		field := &fields[i]
		field.Name = strings.TrimSpace(field.Name)
		if !configIdentifier.MatchString(field.ID) || ids[field.ID] || !configText(field.Name, 120) ||
			!validDefinitionIDs(field.Contexts, 2) || len(field.Contexts) == 0 || !validDefinitionIDs(field.WorkflowIDs, 80) ||
			slices.ContainsFunc(field.Contexts, func(context string) bool { return context != crossSpaceFieldCreate && context != crossSpaceFieldDetail }) ||
			(field.RequiredOnCreate && !slices.Contains(field.Contexts, crossSpaceFieldCreate)) {
			return invalid("invalid_cross_space_field", "跨空间字段须有唯一标识、名称及有效表单范围，创建必填须显示于创建表单")
		}
		ids[field.ID] = true
		slices.Sort(field.Contexts)
		slices.Sort(field.WorkflowIDs)
	}
	return nil
}

func rewriteProjectCrossSpaceFields(fields []ProjectCrossSpaceFieldDefinition, rewrite func(kind, id string) string) []ProjectCrossSpaceFieldDefinition {
	result := slices.Clone(fields)
	for i := range result {
		result[i].Contexts = slices.Clone(result[i].Contexts)
		result[i].WorkflowIDs = rewriteProjectImportReferences(result[i].WorkflowIDs, projectDefinitionWorkflow, rewrite)
		slices.Sort(result[i].WorkflowIDs)
	}
	return result
}

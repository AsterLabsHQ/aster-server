package model

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

// CrossSpaceCandidateScope restricts new links using public work item metadata and visible relation paths.
type CrossSpaceCandidateScope struct {
	ExcludeStatuses []string                              `json:"excludeStatuses,omitempty"`
	TitleContains   string                                `json:"titleContains,omitempty"`
	FieldConditions []CrossSpaceCandidateFieldCondition   `json:"fieldConditions,omitempty"`
	ByBusinessLine  []CrossSpaceCandidateBusinessLineRule `json:"byBusinessLine,omitempty"`
	BySourceField   []CrossSpaceCandidateSourceFieldRule  `json:"bySourceField,omitempty"`
	SharedPath      *CrossSpaceCandidateSharedPath        `json:"sharedPath,omitempty"`
}

type CrossSpaceCandidateBusinessLineRule struct {
	BusinessLineID  string                              `json:"businessLineId"`
	ExcludeStatuses []string                            `json:"excludeStatuses,omitempty"`
	TitleContains   string                              `json:"titleContains,omitempty"`
	FieldConditions []CrossSpaceCandidateFieldCondition `json:"fieldConditions,omitempty"`
}

type CrossSpaceCandidateSourceFieldRule struct {
	ID              string                              `json:"id"`
	When            []CrossSpaceCandidateFieldCondition `json:"when"`
	ExcludeStatuses []string                            `json:"excludeStatuses,omitempty"`
	TitleContains   string                              `json:"titleContains,omitempty"`
	FieldConditions []CrossSpaceCandidateFieldCondition `json:"fieldConditions,omitempty"`
}

type CrossSpaceCandidateFieldCondition struct {
	FieldID  string `json:"fieldId"`
	Kind     string `json:"kind"`
	Operator string `json:"operator"`
	Value    string `json:"value"`
}

type CrossSpaceCandidateField struct {
	ID      string                 `json:"id"`
	Name    string                 `json:"name"`
	Kind    string                 `json:"kind"`
	Options []CandidateFieldOption `json:"options,omitempty"`
}

func (scope CrossSpaceCandidateScope) Empty() bool {
	return len(scope.ExcludeStatuses) == 0 && scope.TitleContains == "" && len(scope.ByBusinessLine) == 0 &&
		len(scope.FieldConditions) == 0 && len(scope.BySourceField) == 0 && scope.SharedPath == nil
}

func missingCandidateScope() error {
	return InvalidCandidateScope("请提供候选范围，无限制时请提交空对象")
}

func NormalizeCandidateScope(input *CrossSpaceCandidateScope) (*CrossSpaceCandidateScope, error) {
	if input == nil {
		return nil, missingCandidateScope()
	}
	statuses, title, err := normalizeCrossSpaceCandidateClause(input.ExcludeStatuses, input.TitleContains)
	if err != nil {
		return nil, err
	}
	if len(input.ByBusinessLine) > 12 {
		return nil, InvalidCandidateScope("最多配置 12 条业务线候选范围")
	}
	conditions, err := normalizeCrossSpaceCandidateFieldConditions(input.FieldConditions)
	if err != nil {
		return nil, err
	}
	scope := &CrossSpaceCandidateScope{ExcludeStatuses: statuses, TitleContains: title, FieldConditions: conditions}
	if input.SharedPath != nil {
		path := *input.SharedPath
		if !ValidIdentifier(path.SourceRelationID) || !ValidIdentifier(path.TargetRelationID) ||
			path.SourceRelationID == path.TargetRelationID {
			return nil, InvalidSharedPath()
		}
		scope.SharedPath = &path
	}
	seen := make(map[string]bool, len(input.ByBusinessLine))
	for _, rule := range input.ByBusinessLine {
		lineID := strings.TrimSpace(rule.BusinessLineID)
		if !ValidIdentifier(lineID) || seen[lineID] {
			return nil, InvalidCandidateScope("业务线标识须有效且唯一")
		}
		statuses, title, err := normalizeCrossSpaceCandidateClause(rule.ExcludeStatuses, rule.TitleContains)
		if err != nil {
			return nil, err
		}
		conditions, err := normalizeCrossSpaceCandidateFieldConditions(rule.FieldConditions)
		if err != nil {
			return nil, err
		}
		if len(statuses) == 0 && title == "" && len(conditions) == 0 {
			return nil, InvalidCandidateScope("业务线候选范围须至少设置一个条件")
		}
		seen[lineID] = true
		scope.ByBusinessLine = append(scope.ByBusinessLine, CrossSpaceCandidateBusinessLineRule{
			BusinessLineID: lineID, ExcludeStatuses: statuses, TitleContains: title, FieldConditions: conditions,
		})
	}
	slices.SortFunc(scope.ByBusinessLine, func(a, b CrossSpaceCandidateBusinessLineRule) int {
		return cmp.Compare(a.BusinessLineID, b.BusinessLineID)
	})
	scope.BySourceField, err = normalizeCrossSpaceCandidateSourceRules(input.BySourceField)
	if err != nil {
		return nil, err
	}
	return scope, nil
}

func normalizeCrossSpaceCandidateSourceRules(input []CrossSpaceCandidateSourceFieldRule) ([]CrossSpaceCandidateSourceFieldRule, error) {
	if len(input) > 12 {
		return nil, InvalidCandidateScope("最多配置 12 条来源字段候选范围")
	}
	var rules []CrossSpaceCandidateSourceFieldRule
	seen := make(map[string]bool, len(input))
	for _, rule := range input {
		if !ValidIdentifier(rule.ID) || seen[rule.ID] {
			return nil, InvalidCandidateScope("来源字段规则标识须有效且唯一")
		}
		when, err := normalizeCrossSpaceCandidateFieldConditions(rule.When)
		if err != nil {
			return nil, err
		}
		if len(when) == 0 {
			return nil, InvalidCandidateScope("请至少设置一个来源字段匹配条件")
		}
		statuses, title, err := normalizeCrossSpaceCandidateClause(rule.ExcludeStatuses, rule.TitleContains)
		if err != nil {
			return nil, err
		}
		conditions, err := normalizeCrossSpaceCandidateFieldConditions(rule.FieldConditions)
		if err != nil {
			return nil, err
		}
		if len(statuses) == 0 && title == "" && len(conditions) == 0 {
			return nil, InvalidCandidateScope("来源字段候选范围须至少设置一个目标条件")
		}
		seen[rule.ID] = true
		rules = append(rules, CrossSpaceCandidateSourceFieldRule{
			ID: rule.ID, When: when, ExcludeStatuses: statuses, TitleContains: title, FieldConditions: conditions,
		})
	}
	slices.SortFunc(rules, func(a, b CrossSpaceCandidateSourceFieldRule) int { return cmp.Compare(a.ID, b.ID) })
	return rules, nil
}

func normalizeCrossSpaceCandidateFieldConditions(input []CrossSpaceCandidateFieldCondition) ([]CrossSpaceCandidateFieldCondition, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > 12 {
		return nil, InvalidCandidateScope("每组最多配置 12 个自定义字段条件")
	}
	seen := make(map[string]bool, len(input))
	for _, condition := range input {
		validOperation := (condition.Kind == "text" && (condition.Operator == "eq" || condition.Operator == "contains")) ||
			(condition.Kind == "select" && condition.Operator == "eq") || (condition.Kind == "multi_select" && condition.Operator == "contains")
		validValue := ValidIdentifier(condition.Value)
		if condition.Kind == "text" {
			validValue = utf8.ValidString(condition.Value) && validCandidateText(condition.Value, 120)
		}
		if !ValidIdentifier(condition.FieldID) || seen[condition.FieldID] || !validOperation || !validValue {
			return nil, InvalidCandidateScope("请选择有效且不重复的字段，填写匹配的条件和值")
		}
		seen[condition.FieldID] = true
	}
	conditions := slices.Clone(input)
	slices.SortFunc(conditions, func(a, b CrossSpaceCandidateFieldCondition) int { return cmp.Compare(a.FieldID, b.FieldID) })
	return conditions, nil
}

func ValidateNewCandidateFields(scope, previous *CrossSpaceCandidateScope, sourceCatalog, targetCatalog []CrossSpaceCandidateField) error {
	if scope == nil {
		return missingCandidateScope()
	}
	if previous == nil {
		previous = &CrossSpaceCandidateScope{}
	}
	targetFields := candidateIndexBy(targetCatalog, func(field CrossSpaceCandidateField) string { return field.ID })
	validateTarget := func(current, old []CrossSpaceCandidateFieldCondition) error {
		return validateNewCrossSpaceCandidateConditions(current, old, targetFields, "请选择对端当前公开的字段和可用选项")
	}
	if err := validateTarget(scope.FieldConditions, previous.FieldConditions); err != nil {
		return err
	}
	oldRules := candidateIndexBy(previous.ByBusinessLine, func(rule CrossSpaceCandidateBusinessLineRule) string { return rule.BusinessLineID })
	for _, rule := range scope.ByBusinessLine {
		if err := validateTarget(rule.FieldConditions, oldRules[rule.BusinessLineID].FieldConditions); err != nil {
			return err
		}
	}
	sourceFields := candidateIndexBy(sourceCatalog, func(field CrossSpaceCandidateField) string { return field.ID })
	oldSourceRules := candidateIndexBy(previous.BySourceField, func(rule CrossSpaceCandidateSourceFieldRule) string { return rule.ID })
	for _, rule := range scope.BySourceField {
		old := oldSourceRules[rule.ID]
		if err := validateNewCrossSpaceCandidateConditions(rule.When, old.When, sourceFields, "请选择本项目当前公开的来源字段和可用选项"); err != nil {
			return err
		}
		if err := validateTarget(rule.FieldConditions, old.FieldConditions); err != nil {
			return err
		}
	}
	return nil
}

func validateNewCrossSpaceCandidateConditions(current, old []CrossSpaceCandidateFieldCondition, fields map[string]CrossSpaceCandidateField, message string) error {
	for _, condition := range current {
		if slices.Contains(old, condition) {
			continue
		}
		field, ok := fields[condition.FieldID]
		if !ok || field.Kind != condition.Kind || (condition.Kind != "text" &&
			!slices.ContainsFunc(field.Options, func(option CandidateFieldOption) bool { return option.ID == condition.Value })) {
			return InvalidCandidateScope(message)
		}
	}
	return nil
}

func normalizeCrossSpaceCandidateClause(statuses []string, title string) ([]string, string, error) {
	statuses = slices.Clone(statuses)
	for i, id := range statuses {
		statuses[i] = strings.TrimSpace(id)
	}
	if !validCandidateIDs(statuses, 24) {
		return nil, "", InvalidCandidateScope("每组最多排除 24 个有效且不重复的状态标识")
	}
	if len(statuses) == 0 {
		statuses = nil
	}
	slices.Sort(statuses)
	title = strings.TrimSpace(title)
	if title != "" && (!utf8.ValidString(title) || !validCandidateText(title, 120)) {
		return nil, "", InvalidCandidateScope("名称包含条件最多填写 120 个有效字符")
	}
	return statuses, title, nil
}

func InvalidCandidateScope(message string) error {
	return errs.Invalid("invalid_cross_space_candidate_scope", message)
}

type CandidateFieldOption struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Color    string `json:"color,omitempty"`
	Disabled bool   `json:"disabled,omitempty"`
	ParentID string `json:"parentId,omitempty"`
}

func validCandidateText(value string, max int) bool {
	return strings.TrimSpace(value) != "" && !strings.ContainsRune(value, 0) && utf8.RuneCountInString(value) <= max
}

func validCandidateIDs(ids []string, limit int) bool {
	if len(ids) > limit {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !ValidIdentifier(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func candidateIndexBy[T any](items []T, id func(T) string) map[string]T {
	result := make(map[string]T, len(items))
	for _, item := range items {
		result[id(item)] = item
	}
	return result
}

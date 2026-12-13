package configengine

import (
	"encoding/json"
	"slices"

	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const (
	BusinessLineDefaultUnavailable    = "business_line_default_unavailable"
	BusinessLineDefaultAmbiguous      = "business_line_default_ambiguous"
	ProjectBusinessLineCreateOptional = "optional"
	ProjectBusinessLineCreateRequired = "required"
	ProjectBusinessLineCreateHidden   = "hidden"
)

type CreateBusinessLineChoice struct {
	LineID           string
	SkipDefault      bool
	ExpectedRevision *int64
}

type CreateBusinessLineSelection struct {
	ID                  string
	SpaceID             string
	RoutingKey          string
	AncestorRoutingKeys []string
}

func EnsureCurrentBusinessLineDirectoryRevision(revision int64, expected *int64) error {
	if expected != nil && revision != *expected {
		return conflict("stale_business_line_directory_revision", "业务线目录已更新，请刷新表单后重试")
	}
	return nil
}

func DefaultBusinessLine(items []BusinessLine, key string) (BusinessLine, string) {
	if key == "" {
		return BusinessLine{}, ""
	}
	var match BusinessLine
	for _, item := range items {
		if !item.EffectiveActive || item.RoutingKey != key {
			continue
		}
		if match.ID != "" {
			return BusinessLine{}, BusinessLineDefaultAmbiguous
		}
		match = item
	}
	if match.ID == "" {
		return BusinessLine{}, BusinessLineDefaultUnavailable
	}
	return match, ""
}

func CreateBusinessLineDefaultError(code string) error {
	if code == BusinessLineDefaultAmbiguous {
		return conflict(code, "业务线默认规则匹配到多条已启用的业务线")
	}
	return conflict(code, "业务线默认规则尚未匹配到已启用的业务线")
}

func UnavailableBusinessLine() error {
	return invalid("invalid_business_line", "请选择当前空间内可用的业务线")
}

func BusinessLineAncestorRoutingKeys(items []BusinessLine, line BusinessLine) []string {
	byID := indexBy(items, func(item BusinessLine) string { return item.ID })
	var keys []string
	for parentID := line.ParentID; parentID != "" && len(keys) < definitionmodel.MaxBusinessLineDepth; {
		parent := byID[parentID]
		keys = append(keys, parent.RoutingKey)
		parentID = parent.ParentID
	}
	return DistinctAncestorRoutingKeys(line.RoutingKey, keys)
}

func DistinctAncestorRoutingKeys(key string, ancestors []string) []string {
	seen := map[string]bool{"": true}
	seen[key] = true
	return slices.DeleteFunc(ancestors, func(ancestor string) bool {
		duplicate := seen[ancestor]
		seen[ancestor] = true
		return duplicate
	})
}

func RequireCreateBusinessLine(policy *ProjectBusinessLineForm, values map[string]json.RawMessage) error {
	if ProjectBusinessLineFormRequired(policy, values) {
		return invalid("business_line_required", "请填写业务线")
	}
	return nil
}

func GeneratedRecordNeedsBusinessLine(policy *ProjectBusinessLineForm, values map[string]json.RawMessage, runtimeFields []string) bool {
	return policy != nil && policy.DefaultRoutingKey == "" &&
		(RequireCreateBusinessLine(policy, values) != nil ||
			(policy.RequiredWhen != nil && slices.Contains(runtimeFields, policy.RequiredWhen.FieldID)))
}

func GeneratedBusinessLineRoutingKey(kind ProjectWorkItemType) string {
	if kind.BusinessLineForm != nil {
		return kind.BusinessLineForm.DefaultRoutingKey
	}
	return ""
}

func ProjectBusinessLineFormRequired(policy *ProjectBusinessLineForm, values map[string]json.RawMessage) bool {
	if policy == nil {
		return false
	}
	return policy.CreateMode == ProjectBusinessLineCreateRequired ||
		(policy.CreateMode == ProjectBusinessLineCreateOptional && workitemmodel.ProjectFormConditionMatches(policy.RequiredWhen, values))
}

func NormalizeProjectBusinessLineForm(policy *ProjectBusinessLineForm) error {
	if policy == nil {
		return nil
	}
	switch policy.CreateMode {
	case ProjectBusinessLineCreateOptional, ProjectBusinessLineCreateRequired, ProjectBusinessLineCreateHidden:
	default:
		return invalid("invalid_business_line_form", "请选择业务线的创建方式")
	}
	if policy.DefaultRoutingKey != "" && !configIdentifier.MatchString(policy.DefaultRoutingKey) {
		return invalid("invalid_business_line_form", "请提供有效的业务线默认路由键")
	}
	if policy.RequiredWhen == nil {
		return nil
	}
	if policy.CreateMode != ProjectBusinessLineCreateOptional {
		return invalid("invalid_business_line_form", "仅可选业务线支持按条件必填")
	}
	conditions := []ProjectFormCondition{*policy.RequiredWhen}
	if err := NormalizeRuleFieldConditions(conditions, "invalid_business_line_form_condition", "业务线条件必填须使用有效的单选选项标识"); err != nil {
		return err
	}
	policy.RequiredWhen = &conditions[0]
	return nil
}

func RewriteProjectBusinessLineForm(policy *ProjectBusinessLineForm, rewrite func(kind, id string) string) *ProjectBusinessLineForm {
	if policy == nil {
		return nil
	}
	result := *policy
	if policy.RequiredWhen != nil {
		condition := *policy.RequiredWhen
		condition.FieldID = rewrite(ProjectDefinitionField, condition.FieldID)
		condition.Equals = slices.Clone(condition.Equals)
		result.RequiredWhen = &condition
	}
	return &result
}

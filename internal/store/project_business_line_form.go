package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

const (
	businessLineDefaultUnavailable    = "business_line_default_unavailable"
	businessLineDefaultAmbiguous      = "business_line_default_ambiguous"
	projectBusinessLineCreateOptional = "optional"
	projectBusinessLineCreateRequired = "required"
	projectBusinessLineCreateHidden   = "hidden"
)

type createBusinessLineChoice struct {
	lineID           string
	skipDefault      bool
	expectedRevision *int64
}

type createBusinessLineSelection struct {
	id                  string
	spaceID             string
	routingKey          string
	ancestorRoutingKeys []string
}

func (input CreateRecordInput) businessLineChoice() createBusinessLineChoice {
	return createBusinessLineChoice{
		lineID: input.BusinessLineID, skipDefault: input.SkipBusinessLineDefault,
		expectedRevision: input.ExpectedBusinessLineDirectoryRevision,
	}
}

func resolveProjectCreateBusinessLine(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	policy *ProjectBusinessLineForm, values map[string]json.RawMessage, choice createBusinessLineChoice, write bool) (createBusinessLineSelection, error) {
	if choice.lineID == "" && !choice.skipDefault && choice.expectedRevision == nil &&
		(policy == nil || policy.DefaultRoutingKey == "") {
		return createBusinessLineSelection{}, requireCreateBusinessLine(policy, values)
	}
	var spaceID string
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`, tenantID, projectID).Scan(&spaceID); err != nil {
		return createBusinessLineSelection{}, err
	}
	return resolveSpaceCreateBusinessLine(ctx, tx, tenantID, spaceID, policy, values, choice, write)
}

func resolveSpaceCreateBusinessLine(ctx context.Context, tx *sql.Tx, tenantID, spaceID string,
	policy *ProjectBusinessLineForm, values map[string]json.RawMessage, choice createBusinessLineChoice, write bool) (createBusinessLineSelection, error) {
	if policy != nil && policy.CreateMode == projectBusinessLineCreateHidden && (choice.lineID != "" || choice.skipDefault) {
		return createBusinessLineSelection{}, &Error{Status: 403, Code: "business_line_create_field_hidden", Message: "当前创建表单由项目配置业务线"}
	}
	if choice.skipDefault && (choice.lineID != "" || policy == nil || policy.DefaultRoutingKey == "") {
		return createBusinessLineSelection{}, invalid("invalid_business_line_default_choice", "仅在使用可见的业务线默认值时可以选择不采用默认值")
	}
	if choice.expectedRevision != nil && (*choice.expectedRevision < 0 || (policy == nil && choice.lineID == "")) {
		return createBusinessLineSelection{}, invalid("invalid_revision", "预期目录修订号须为非负整数，并与业务线选择或表单配置一同使用")
	}
	useDefault := choice.lineID == "" && !choice.skipDefault && policy != nil && policy.DefaultRoutingKey != ""
	if choice.lineID == "" && !useDefault && choice.expectedRevision == nil {
		return createBusinessLineSelection{}, requireCreateBusinessLine(policy, values)
	}

	revision, err := readCreateBusinessLineDirectoryRevision(ctx, tx, tenantID, spaceID, write)
	if err != nil {
		return createBusinessLineSelection{}, err
	}
	if err := ensureCurrentBusinessLineDirectoryRevision(revision, choice.expectedRevision); err != nil {
		return createBusinessLineSelection{}, err
	}
	if choice.lineID != "" {
		if revision == 0 {
			return createBusinessLineSelection{}, unavailableBusinessLine()
		}
		routing, _, err := readActiveBusinessLineRouting(ctx, tx, tenantID, spaceID, choice.lineID)
		if err != nil {
			return createBusinessLineSelection{}, err
		}
		return createBusinessLineSelection{id: choice.lineID, routingKey: routing.key, spaceID: spaceID, ancestorRoutingKeys: routing.ancestors}, nil
	}
	if useDefault {
		if revision == 0 {
			return createBusinessLineSelection{}, createBusinessLineDefaultError(businessLineDefaultUnavailable)
		}
		directory, err := readBusinessLineDirectory(ctx, tx, tenantID, spaceID, false)
		if err != nil {
			return createBusinessLineSelection{}, err
		}
		match, issue := defaultBusinessLine(directory.Items, policy.DefaultRoutingKey)
		if issue != "" {
			return createBusinessLineSelection{}, createBusinessLineDefaultError(issue)
		}
		return createBusinessLineSelection{id: match.ID, routingKey: match.RoutingKey, spaceID: spaceID,
			ancestorRoutingKeys: businessLineAncestorRoutingKeys(directory.Items, match)}, nil
	}
	return createBusinessLineSelection{}, requireCreateBusinessLine(policy, values)
}

func readCreateBusinessLineDirectoryRevision(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, write bool) (int64, error) {
	query := businessLineDirectoryRevisionSQL
	if write {
		query += ` FOR SHARE`
	}
	var revision int64
	err := tx.QueryRowContext(ctx, query, tenantID, spaceID).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return revision, err
}

func ensureCurrentBusinessLineDirectoryRevision(revision int64, expected *int64) error {
	if expected != nil && revision != *expected {
		return conflict("stale_business_line_directory_revision", "业务线目录已更新，请刷新表单后重试")
	}
	return nil
}

func defaultBusinessLine(items []BusinessLine, key string) (BusinessLine, string) {
	if key == "" {
		return BusinessLine{}, ""
	}
	var match BusinessLine
	for _, item := range items {
		if !item.EffectiveActive || item.RoutingKey != key {
			continue
		}
		if match.ID != "" {
			return BusinessLine{}, businessLineDefaultAmbiguous
		}
		match = item
	}
	if match.ID == "" {
		return BusinessLine{}, businessLineDefaultUnavailable
	}
	return match, ""
}

func createBusinessLineDefaultError(code string) error {
	if code == businessLineDefaultAmbiguous {
		return conflict(code, "业务线默认规则匹配到多条已启用的业务线")
	}
	return conflict(code, "业务线默认规则尚未匹配到已启用的业务线")
}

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

package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

const (
	projectBusinessLineCreateOptional = "optional"
	projectBusinessLineCreateRequired = "required"

	businessLineDirectoryRevisionSQL = `SELECT revision FROM space_business_line_directories WHERE (tenant_id, space_id) = ($1, $2)`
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

type businessLineRouting struct {
	key       string
	ancestors []string
}

func unavailableBusinessLine() error {
	return invalid("invalid_business_line", "请选择当前空间内可用的业务线")
}

func businessLineChoiceFromInput(input workitembiz.CreateWorkItemInput) createBusinessLineChoice {
	return createBusinessLineChoice{
		lineID:           input.BusinessLineID,
		skipDefault:      input.SkipBusinessLineDefault,
		expectedRevision: input.ExpectedBusinessLineDirectoryRevision,
	}
}

func projectFormConditionMatches(condition *configmodel.ProjectFormCondition, values map[string]json.RawMessage) bool {
	return condition != nil && nodeConditionMatches(configmodel.ProjectNodeCondition(*condition), values)
}

func nodeConditionMatches(condition configmodel.ProjectNodeCondition, values map[string]json.RawMessage) bool {
	var actual, expected any
	if json.Unmarshal(values[condition.FieldID], &actual) != nil || json.Unmarshal(condition.Equals, &expected) != nil {
		return false
	}
	switch value := expected.(type) {
	case string:
		actual, ok := actual.(string)
		return ok && actual == value
	case bool:
		actual, ok := actual.(bool)
		return ok && actual == value
	default:
		return false
	}
}

func recordCreationRuleMatches(conditions []configmodel.ProjectFormCondition, requiredBusinessLineKey, selectedBusinessLineKey string, values map[string]json.RawMessage) bool {
	return (requiredBusinessLineKey == "" || requiredBusinessLineKey == selectedBusinessLineKey) &&
		!slices.ContainsFunc(conditions, func(condition configmodel.ProjectFormCondition) bool {
			return !projectFormConditionMatches(&condition, values)
		})
}

func selectRecordCreationWorkflowForBusinessLine(kind configmodel.ProjectWorkItemType, explicit string, values map[string]json.RawMessage, businessLineKey string) string {
	if explicit != "" {
		return explicit
	}
	for _, rule := range kind.WorkflowSelectionRules {
		if (rule.BusinessLineKey != "" || len(rule.Conditions) != 0) &&
			recordCreationRuleMatches(rule.Conditions, rule.BusinessLineKey, businessLineKey, values) {
			return rule.WorkflowID
		}
	}
	return kind.DefaultWorkflowID
}

func projectBusinessLineFormRequired(policy *configmodel.ProjectBusinessLineForm, values map[string]json.RawMessage) bool {
	if policy == nil {
		return false
	}
	return policy.CreateMode == projectBusinessLineCreateRequired ||
		(policy.CreateMode == projectBusinessLineCreateOptional && projectFormConditionMatches(policy.RequiredWhen, values))
}

func resolveProjectCreateBusinessLine(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	policy *configmodel.ProjectBusinessLineForm, values map[string]json.RawMessage, choice createBusinessLineChoice, write bool,
) (createBusinessLineSelection, error) {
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
	policy *configmodel.ProjectBusinessLineForm, values map[string]json.RawMessage, choice createBusinessLineChoice, write bool,
) (createBusinessLineSelection, error) {
	if policy != nil && policy.CreateMode == projectBusinessLineCreateHidden && (choice.lineID != "" || choice.skipDefault) {
		return createBusinessLineSelection{}, forbidden("business_line_create_field_hidden", "当前创建表单由项目配置业务线")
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
		directory, err := readBusinessLineDirectory(ctx, tx, tenantID, spaceID)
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
	var revision int64
	var err error
	if write {
		err = tx.QueryRowContext(ctx, businessLineDirectoryRevisionSQL+` FOR SHARE`, tenantID, spaceID).Scan(&revision)
	} else {
		err = tx.QueryRowContext(ctx, businessLineDirectoryRevisionSQL, tenantID, spaceID).Scan(&revision)
	}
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

func checkTaskTemplateBusinessLineDirectory(ctx context.Context, tx *sql.Tx, tenantID, projectID string, expected *int64) error {
	if expected == nil {
		return nil
	}
	var spaceID string
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`, tenantID, projectID).Scan(&spaceID); err != nil {
		return err
	}
	revision, err := readCreateBusinessLineDirectoryRevision(ctx, tx, tenantID, spaceID, true)
	if err != nil {
		return err
	}
	return ensureCurrentBusinessLineDirectoryRevision(revision, expected)
}

func createBusinessLineDefaultError(code string) error {
	if code == businessLineDefaultAmbiguous {
		return conflict(code, "业务线默认规则匹配到多条已启用的业务线")
	}
	return conflict(code, "业务线默认规则尚未匹配到已启用的业务线")
}

func requireCreateBusinessLine(policy *configmodel.ProjectBusinessLineForm, values map[string]json.RawMessage) error {
	if projectBusinessLineFormRequired(policy, values) {
		return invalid("business_line_required", "请填写业务线")
	}
	return nil
}

func resolveRecordBusinessLine(ctx context.Context, tx *sql.Tx, tenantID, projectID, lineID string, write bool) (string, string, int64, error) {
	if !workitembiz.ConfigIdentifier.MatchString(lineID) {
		return "", "", 0, unavailableBusinessLine()
	}
	var spaceID string
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`, tenantID, projectID).Scan(&spaceID); err != nil {
		return "", "", 0, err
	}
	if write {
		var revision int64
		err := tx.QueryRowContext(ctx, businessLineDirectoryRevisionSQL+` FOR SHARE`, tenantID, spaceID).Scan(&revision)
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", 0, unavailableBusinessLine()
		}
		if err != nil {
			return "", "", 0, err
		}
	}
	routing, revision, err := readActiveBusinessLineRouting(ctx, tx, tenantID, spaceID, lineID)
	if err != nil {
		return "", "", revision, err
	}
	return spaceID, routing.key, revision, nil
}

func readActiveBusinessLineRouting(ctx context.Context, tx *sql.Tx, tenantID, spaceID, lineID string) (businessLineRouting, int64, error) {
	var active bool
	var routing businessLineRouting
	var ancestors []byte
	var revision int64
	err := tx.QueryRowContext(ctx, `WITH RECURSIVE ancestors(id, parent_id, active, routing_key, depth) AS (
		SELECT id, parent_id, active, routing_key, 1 FROM space_business_lines WHERE (tenant_id, space_id, id) = ($1, $2, $3)
		UNION ALL
		SELECT parent.id, parent.parent_id, parent.active, parent.routing_key, child.depth + 1 FROM ancestors child
		JOIN space_business_lines parent ON (parent.tenant_id, parent.space_id, parent.id) = ($1, $2, child.parent_id)
		WHERE child.depth < $4
	) SELECT COALESCE((`+businessLineDirectoryRevisionSQL+`), 0),
		COALESCE(bool_and(active) AND bool_or(parent_id IS NULL), false),
		COALESCE(max(routing_key) FILTER (WHERE depth = 1), ''),
		COALESCE(jsonb_agg(routing_key ORDER BY depth) FILTER (WHERE depth > 1 AND routing_key IS NOT NULL), '[]'::jsonb)
		FROM ancestors`, tenantID, spaceID, lineID, definitionmodel.MaxBusinessLineDepth).Scan(&revision, &active, &routing.key, &ancestors)
	if err != nil {
		return businessLineRouting{}, 0, err
	}
	if !active {
		return businessLineRouting{}, revision, unavailableBusinessLine()
	}
	if err := json.Unmarshal(ancestors, &routing.ancestors); err != nil {
		return businessLineRouting{}, 0, err
	}
	routing.ancestors = distinctAncestorRoutingKeys(routing.key, routing.ancestors)
	return routing, revision, nil
}

func distinctAncestorRoutingKeys(key string, ancestors []string) []string {
	seen := map[string]bool{"": true}
	seen[key] = true
	result := make([]string, 0, len(ancestors))
	for _, ancestor := range ancestors {
		if !seen[ancestor] {
			seen[ancestor] = true
			result = append(result, ancestor)
		}
	}
	return result
}

func readHistoricalRecordBusinessLineRoutingKey(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (string, error) {
	var key string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(line.routing_key, '')
		FROM records r
		JOIN space_business_lines line ON (line.tenant_id, line.space_id, line.id) =
			(r.tenant_id, r.business_line_space_id, r.business_line_id)
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)`, tenantID, projectID, recordID).Scan(&key)
	return key, err
}

package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

const (
	maxBusinessLines     = 2000
	maxBusinessLineDepth = 32
)

type BusinessLineDefinition struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	ParentID   string `json:"parentId,omitempty"`
	Position   int    `json:"position"`
	Active     bool   `json:"active"`
	RoutingKey string `json:"routingKey,omitempty"`
}

type BusinessLine struct {
	BusinessLineDefinition
	EffectiveActive bool `json:"effectiveActive"`
}

type BusinessLineDirectory struct {
	Revision int64          `json:"revision"`
	Items    []BusinessLine `json:"items"`
}

type ReplaceBusinessLineDirectoryInput struct {
	Revision int64                    `json:"revision"`
	Items    []BusinessLineDefinition `json:"items"`
}

func (s *Store) SpaceBusinessLines(ctx context.Context, actor Principal, spaceID string) (BusinessLineDirectory, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return BusinessLineDirectory{}, err
	}
	defer tx.Rollback()
	if _, err := spaceAccess(ctx, tx, actor, spaceID, false); err != nil {
		return BusinessLineDirectory{}, err
	}
	result, err := readBusinessLineDirectory(ctx, tx, actor.TenantID, spaceID, false)
	if err != nil {
		return BusinessLineDirectory{}, err
	}
	return result, tx.Commit()
}

func (s *Store) ProjectBusinessLines(ctx context.Context, actor Principal, projectID string) (BusinessLineDirectory, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return BusinessLineDirectory{}, err
	}
	defer tx.Rollback()
	if _, err := projectRevisionForScope(ctx, tx, actor, projectID, ApplicationScopeWorkItemsRead, false); err != nil {
		return BusinessLineDirectory{}, err
	}
	var spaceID string
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`, actor.TenantID, projectID).Scan(&spaceID); err != nil {
		return BusinessLineDirectory{}, err
	}
	result, err := readBusinessLineDirectory(ctx, tx, actor.TenantID, spaceID, false)
	if err != nil {
		return BusinessLineDirectory{}, err
	}
	return result, tx.Commit()
}

func (s *Store) ReplaceSpaceBusinessLines(ctx context.Context, actor Principal, spaceID string, input ReplaceBusinessLineDirectoryInput) (BusinessLineDirectory, error) {
	if input.Revision < 0 || input.Items == nil {
		return BusinessLineDirectory{}, invalidBusinessLineDirectory("请提供有效的目录修订号及完整的业务线列表")
	}
	items, err := projectBusinessLineTree(input.Items)
	if err != nil {
		return BusinessLineDirectory{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BusinessLineDirectory{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return BusinessLineDirectory{}, err
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, true); err != nil {
		return BusinessLineDirectory{}, err
	}
	current, err := readBusinessLineDirectory(ctx, tx, actor.TenantID, spaceID, true)
	if err != nil {
		return BusinessLineDirectory{}, err
	}
	if current.Revision != input.Revision {
		return BusinessLineDirectory{}, conflict("stale_business_line_directory_revision", "业务线目录已更新，请刷新后重试")
	}
	if slices.Equal(current.Items, items) {
		return current, tx.Commit()
	}
	definitions := make([]BusinessLineDefinition, 0, len(items))
	kept := make(map[string]bool, len(items))
	for _, item := range items {
		kept[item.ID] = true
		definitions = append(definitions, item.BusinessLineDefinition)
	}
	for _, item := range current.Items {
		if !kept[item.ID] {
			return BusinessLineDirectory{}, invalidBusinessLineDirectory("停用已有业务线时须保留业务线标识")
		}
	}
	encoded, err := json.Marshal(definitions)
	if err != nil {
		return BusinessLineDirectory{}, err
	}
	result := BusinessLineDirectory{Revision: current.Revision + 1, Items: items}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_business_line_directories (tenant_id, space_id, revision)
		VALUES ($1, $2, $3) ON CONFLICT (tenant_id, space_id) DO UPDATE SET revision = EXCLUDED.revision`,
		actor.TenantID, spaceID, result.Revision); err != nil {
		return BusinessLineDirectory{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_business_lines (tenant_id, space_id, id, name, parent_id, sort_position, active, routing_key)
		SELECT $1, $2, line.id, line.name, NULLIF(line."parentId", ''), line."position", line.active, line."routingKey"
		FROM jsonb_to_recordset($3::jsonb) AS line(id text, name text, "parentId" text, "position" integer, active boolean, "routingKey" text)
		ON CONFLICT (tenant_id, space_id, id) DO UPDATE SET name = EXCLUDED.name, parent_id = EXCLUDED.parent_id,
			sort_position = EXCLUDED.sort_position, active = EXCLUDED.active, routing_key = EXCLUDED.routing_key
		WHERE (space_business_lines.name, space_business_lines.parent_id, space_business_lines.sort_position,
			space_business_lines.active, space_business_lines.routing_key)
			IS DISTINCT FROM (EXCLUDED.name, EXCLUDED.parent_id, EXCLUDED.sort_position, EXCLUDED.active, EXCLUDED.routing_key)`,
		actor.TenantID, spaceID, string(encoded)); err != nil {
		return BusinessLineDirectory{}, err
	}
	if err := tx.Commit(); err != nil {
		return BusinessLineDirectory{}, err
	}
	return result, nil
}

const businessLineDirectoryRevisionSQL = `SELECT revision FROM space_business_line_directories WHERE (tenant_id, space_id) = ($1, $2)`

func readBusinessLineDirectory(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, lock bool) (BusinessLineDirectory, error) {
	result := BusinessLineDirectory{Items: []BusinessLine{}}
	query := businessLineDirectoryRevisionSQL
	if lock {
		query += ` FOR UPDATE`
	}
	err := tx.QueryRowContext(ctx, query, tenantID, spaceID).Scan(&result.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return BusinessLineDirectory{}, err
	}
	definitions, err := queryRows(ctx, tx, func(row scanner) (BusinessLineDefinition, error) {
		var item BusinessLineDefinition
		err := row.Scan(&item.ID, &item.Name, &item.ParentID, &item.Position, &item.Active, &item.RoutingKey)
		return item, err
	}, `SELECT id, name, COALESCE(parent_id, ''), sort_position, active, COALESCE(routing_key, '')
		FROM space_business_lines WHERE (tenant_id, space_id) = ($1, $2)`, tenantID, spaceID)
	if err != nil {
		return BusinessLineDirectory{}, err
	}
	result.Items, err = projectBusinessLineTree(definitions)
	return result, err
}

func projectBusinessLineTree(definitions []BusinessLineDefinition) ([]BusinessLine, error) {
	if len(definitions) > maxBusinessLines {
		return nil, invalidBusinessLineDirectory("一个空间最多配置 2000 条业务线")
	}
	children := make(map[string][]BusinessLineDefinition)
	ids := make(map[string]bool, len(definitions))
	for _, definition := range definitions {
		definition.Name = strings.TrimSpace(definition.Name)
		if !configIdentifier.MatchString(definition.ID) || ids[definition.ID] || !configText(definition.Name, 120) ||
			definition.Position < 0 || definition.Position > 1000000 {
			return nil, invalidBusinessLineDirectory("业务线须有唯一有效的标识、名称及排序值")
		}
		if definition.RoutingKey != "" && !configIdentifier.MatchString(definition.RoutingKey) {
			return nil, invalidBusinessLineDirectory("业务线规则键须使用有效的标识")
		}
		ids[definition.ID] = true
		children[definition.ParentID] = append(children[definition.ParentID], definition)
	}
	for parentID, siblings := range children {
		if parentID != "" && !ids[parentID] {
			return nil, invalidBusinessLineDirectory("业务线上级须属于当前目录")
		}
		slices.SortFunc(siblings, func(a, b BusinessLineDefinition) int {
			return cmp.Or(cmp.Compare(a.Position, b.Position), cmp.Compare(a.ID, b.ID))
		})
	}
	result := make([]BusinessLine, 0, len(definitions))
	var appendChildren func(string, bool, int) error
	appendChildren = func(parentID string, parentActive bool, depth int) error {
		if len(children[parentID]) != 0 && depth > maxBusinessLineDepth {
			return invalidBusinessLineDirectory("业务线最多嵌套 32 层")
		}
		for _, child := range children[parentID] {
			active := parentActive && child.Active
			result = append(result, BusinessLine{BusinessLineDefinition: child, EffectiveActive: active})
			if err := appendChildren(child.ID, active, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := appendChildren("", true, 1); err != nil {
		return nil, err
	}
	if len(result) != len(definitions) {
		return nil, invalidBusinessLineDirectory("业务线上级关系不能成环")
	}
	return result, nil
}

func invalidBusinessLineDirectory(message string) error {
	return invalid("invalid_business_line_directory", message)
}

func resolveRecordBusinessLine(ctx context.Context, tx *sql.Tx, tenantID, projectID, lineID string, write bool) (string, string, int64, error) {
	if !configIdentifier.MatchString(lineID) {
		return "", "", 0, unavailableBusinessLine()
	}
	var spaceID string
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`, tenantID, projectID).Scan(&spaceID); err != nil {
		return "", "", 0, err
	}
	if write {
		// Directory changes lock the head before changing the lineage. Keep the
		// shared lock until the work-item transaction commits its routing and assignment.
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

type businessLineRouting struct {
	key       string
	ancestors []string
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
		FROM ancestors`, tenantID, spaceID, lineID, maxBusinessLineDepth).Scan(&revision, &active, &routing.key, &ancestors)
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

func businessLineAncestorRoutingKeys(items []BusinessLine, line BusinessLine) []string {
	byID := indexBy(items, func(item BusinessLine) string { return item.ID })
	var keys []string
	for parentID := line.ParentID; parentID != "" && len(keys) < maxBusinessLineDepth; {
		parent := byID[parentID]
		keys = append(keys, parent.RoutingKey)
		parentID = parent.ParentID
	}
	return distinctAncestorRoutingKeys(line.RoutingKey, keys)
}

func distinctAncestorRoutingKeys(key string, ancestors []string) []string {
	seen := map[string]bool{"": true}
	seen[key] = true
	return slices.DeleteFunc(ancestors, func(ancestor string) bool {
		duplicate := seen[ancestor]
		seen[ancestor] = true
		return duplicate
	})
}

func unavailableBusinessLine() error {
	return invalid("invalid_business_line", "请选择当前空间内可用的业务线")
}

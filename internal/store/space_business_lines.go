package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"ones.local/backend/internal/definitionkit"
)

const maxBusinessLineDepth = definitionkit.MaxBusinessLineDepth

type BusinessLineDefinition = definitionkit.BusinessLineDefinition
type BusinessLine = definitionkit.BusinessLine
type BusinessLineDirectory = definitionkit.BusinessLineDirectory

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
	result.Items, err = definitionkit.ProjectBusinessLineTree(definitions)
	return result, err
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

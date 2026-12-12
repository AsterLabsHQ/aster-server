package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"ones.local/backend/internal/contracts/definitioncontract"
	"ones.local/backend/internal/platform/errs"
)

type BusinessLineDefinition = definitioncontract.BusinessLineDefinition
type BusinessLine = definitioncontract.BusinessLine
type BusinessLineDirectory = definitioncontract.BusinessLineDirectory

// ProjectBusinessLineAccess checks the current project's read authorization in the directory's transaction.
type ProjectBusinessLineAccess func(context.Context, *sql.Tx, Actor, string) error

func WithProjectBusinessLineAccess(check ProjectBusinessLineAccess) Option {
	return func(service *Service) { service.projectBusinessLineAccess = check }
}

type ReplaceBusinessLineDirectoryInput struct {
	Revision int64                    `json:"revision"`
	Items    []BusinessLineDefinition `json:"items"`
}

func (s *Service) SpaceBusinessLines(ctx context.Context, actor Actor, spaceID string) (BusinessLineDirectory, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (BusinessLineDirectory, error) {
		if _, err := spaceAccess(ctx, tx, actor, spaceID, false); err != nil {
			return BusinessLineDirectory{}, err
		}
		return readBusinessLineDirectory(ctx, tx, actor.TenantID(), spaceID, false)
	})
}

func (s *Service) ProjectBusinessLines(ctx context.Context, actor Actor, projectID string) (BusinessLineDirectory, error) {
	if actor.IsApplication() && actor.Bearer.Subject() != actor.Subject {
		return BusinessLineDirectory{}, errs.Unauthorized("invalid_token", "应用访问令牌无效或已过期")
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (BusinessLineDirectory, error) {
		if s.projectBusinessLineAccess == nil {
			return BusinessLineDirectory{}, errors.New("definition service has no project business line authorizer")
		}
		if err := s.projectBusinessLineAccess(ctx, tx, actor, projectID); err != nil {
			return BusinessLineDirectory{}, err
		}
		var spaceID string
		if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`, actor.TenantID(), projectID).Scan(&spaceID); err != nil {
			return BusinessLineDirectory{}, err
		}
		return readBusinessLineDirectory(ctx, tx, actor.TenantID(), spaceID, false)
	})
}

func (s *Service) ReplaceSpaceBusinessLines(ctx context.Context, actor Actor, spaceID string, input ReplaceBusinessLineDirectoryInput) (BusinessLineDirectory, error) {
	if input.Revision < 0 || input.Items == nil {
		return BusinessLineDirectory{}, invalidBusinessLineDirectory("请提供有效的目录修订号及完整的业务线列表")
	}
	items, err := definitioncontract.ProjectBusinessLineTree(input.Items)
	if err != nil {
		return BusinessLineDirectory{}, err
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (BusinessLineDirectory, error) {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return BusinessLineDirectory{}, err
		}
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, true); err != nil {
			return BusinessLineDirectory{}, err
		}
		current, err := readBusinessLineDirectory(ctx, tx, actor.TenantID(), spaceID, true)
		if err != nil {
			return BusinessLineDirectory{}, err
		}
		if current.Revision != input.Revision {
			return BusinessLineDirectory{}, conflict("stale_business_line_directory_revision", "业务线目录已更新，请刷新后重试")
		}
		if slices.Equal(current.Items, items) {
			return current, nil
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
			actor.TenantID(), spaceID, result.Revision); err != nil {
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
			actor.TenantID(), spaceID, string(encoded)); err != nil {
			return BusinessLineDirectory{}, err
		}
		return result, nil
	})
}

const businessLineDirectoryRevisionSQL = `SELECT revision FROM space_business_line_directories WHERE (tenant_id, space_id) = ($1, $2)`
const lockBusinessLineDirectoryRevisionSQL = businessLineDirectoryRevisionSQL + ` FOR UPDATE`

func readBusinessLineDirectory(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, lock bool) (BusinessLineDirectory, error) {
	result := BusinessLineDirectory{Items: []BusinessLine{}}
	var err error
	if lock {
		err = tx.QueryRowContext(ctx, lockBusinessLineDirectoryRevisionSQL, tenantID, spaceID).Scan(&result.Revision)
	} else {
		err = tx.QueryRowContext(ctx, businessLineDirectoryRevisionSQL, tenantID, spaceID).Scan(&result.Revision)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return BusinessLineDirectory{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, name, COALESCE(parent_id, ''), sort_position, active, COALESCE(routing_key, '')
		FROM space_business_lines WHERE (tenant_id, space_id) = ($1, $2)`, tenantID, spaceID)
	definitions, err := querySpaceRows(rows, err, func(row scanner) (BusinessLineDefinition, error) {
		var item BusinessLineDefinition
		err := row.Scan(&item.ID, &item.Name, &item.ParentID, &item.Position, &item.Active, &item.RoutingKey)
		return item, err
	})
	if err != nil {
		return BusinessLineDirectory{}, err
	}
	result.Items, err = definitioncontract.ProjectBusinessLineTree(definitions)
	return result, err
}

func invalidBusinessLineDirectory(message string) error {
	return invalid("invalid_business_line_directory", message)
}

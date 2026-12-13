package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

type BusinessLine = definitionmodel.BusinessLine

// ProjectBusinessLineAccess checks the current project's read authorization in the directory's transaction.
type ProjectBusinessLineAccess func(context.Context, *sql.Tx, definitionbiz.Actor, string) error

func WithProjectBusinessLineAccess(check ProjectBusinessLineAccess) Option {
	return func(service *Service) { service.projectBusinessLineAccess = check }
}

func (s *Service) SpaceBusinessLines(ctx context.Context, actor definitionbiz.Actor, spaceID string) (definitionbiz.BusinessLineDirectory, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.BusinessLineDirectory, error) {
		if _, err := spaceAccess(ctx, tx, actor, spaceID, false); err != nil {
			return definitionbiz.BusinessLineDirectory{}, err
		}
		return readBusinessLineDirectory(ctx, tx, actor.TenantID(), spaceID, false)
	})
}

func (s *Service) ProjectBusinessLines(ctx context.Context, actor definitionbiz.Actor, projectID string) (definitionbiz.BusinessLineDirectory, error) {
	if actor.IsApplication() && actor.Bearer.Subject() != actor.Subject {
		return definitionbiz.BusinessLineDirectory{}, errs.Unauthorized("invalid_token", "应用访问令牌无效或已过期")
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.BusinessLineDirectory, error) {
		if s.projectBusinessLineAccess == nil {
			return definitionbiz.BusinessLineDirectory{}, errors.New("definition service has no project business line authorizer")
		}
		if err := s.projectBusinessLineAccess(ctx, tx, actor, projectID); err != nil {
			return definitionbiz.BusinessLineDirectory{}, err
		}
		var spaceID string
		if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`, actor.TenantID(), projectID).Scan(&spaceID); err != nil {
			return definitionbiz.BusinessLineDirectory{}, err
		}
		return readBusinessLineDirectory(ctx, tx, actor.TenantID(), spaceID, false)
	})
}

func (s *Service) ReplaceSpaceBusinessLines(ctx context.Context, actor definitionbiz.Actor, spaceID string, input definitionbiz.ReplaceBusinessLineDirectoryInput) (definitionbiz.BusinessLineDirectory, error) {
	if input.Revision < 0 || input.Items == nil {
		return definitionbiz.BusinessLineDirectory{}, invalidBusinessLineDirectory("请提供有效的目录修订号及完整的业务线列表")
	}
	items, err := definitionmodel.ProjectBusinessLineTree(input.Items)
	if err != nil {
		return definitionbiz.BusinessLineDirectory{}, err
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.BusinessLineDirectory, error) {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return definitionbiz.BusinessLineDirectory{}, err
		}
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, true); err != nil {
			return definitionbiz.BusinessLineDirectory{}, err
		}
		current, err := readBusinessLineDirectory(ctx, tx, actor.TenantID(), spaceID, true)
		if err != nil {
			return definitionbiz.BusinessLineDirectory{}, err
		}
		if current.Revision != input.Revision {
			return definitionbiz.BusinessLineDirectory{}, conflict("stale_business_line_directory_revision", "业务线目录已更新，请刷新后重试")
		}
		if slices.Equal(current.Items, items) {
			return current, nil
		}
		definitions := make([]definitionbiz.BusinessLineDefinition, 0, len(items))
		kept := make(map[string]bool, len(items))
		for _, item := range items {
			kept[item.ID] = true
			definitions = append(definitions, item.BusinessLineDefinition)
		}
		for _, item := range current.Items {
			if !kept[item.ID] {
				return definitionbiz.BusinessLineDirectory{}, invalidBusinessLineDirectory("停用已有业务线时须保留业务线标识")
			}
		}
		encoded, err := json.Marshal(definitions)
		if err != nil {
			return definitionbiz.BusinessLineDirectory{}, err
		}
		result := definitionbiz.BusinessLineDirectory{Revision: current.Revision + 1, Items: items}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_business_line_directories (tenant_id, space_id, revision)
			VALUES ($1, $2, $3) ON CONFLICT (tenant_id, space_id) DO UPDATE SET revision = EXCLUDED.revision`,
			actor.TenantID(), spaceID, result.Revision); err != nil {
			return definitionbiz.BusinessLineDirectory{}, err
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
			return definitionbiz.BusinessLineDirectory{}, err
		}
		return result, nil
	})
}

const businessLineDirectoryRevisionSQL = `SELECT revision FROM space_business_line_directories WHERE (tenant_id, space_id) = ($1, $2)`

const lockBusinessLineDirectoryRevisionSQL = businessLineDirectoryRevisionSQL + ` FOR UPDATE`

func readBusinessLineDirectory(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, lock bool) (definitionbiz.BusinessLineDirectory, error) {
	result := definitionbiz.BusinessLineDirectory{Items: []BusinessLine{}}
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
		return definitionbiz.BusinessLineDirectory{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, name, COALESCE(parent_id, ''), sort_position, active, COALESCE(routing_key, '')
		FROM space_business_lines WHERE (tenant_id, space_id) = ($1, $2)`, tenantID, spaceID)
	definitions, err := querySpaceRows(rows, err, func(row scanner) (definitionbiz.BusinessLineDefinition, error) {
		var item definitionbiz.BusinessLineDefinition
		err := row.Scan(&item.ID, &item.Name, &item.ParentID, &item.Position, &item.Active, &item.RoutingKey)
		return item, err
	})
	if err != nil {
		return definitionbiz.BusinessLineDirectory{}, err
	}
	result.Items, err = definitionmodel.ProjectBusinessLineTree(definitions)
	return result, err
}

func invalidBusinessLineDirectory(message string) error {
	return invalid("invalid_business_line_directory", message)
}

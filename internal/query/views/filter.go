package views

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/definitionkit/configengine"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
)

func loadRecordFilterFields(ctx context.Context, access readAccess, typeID string, fieldIDs []string) (map[string]configengine.RecordFilterField, error) {
	if typeID == "" {
		return nil, errs.Invalid("record_filter_requires_type", "按字段筛选时必须选择一个工作项类型")
	}
	groupGrant := authzsql.ActivePermissionGroup(
		authzsql.Ref("kind.tenant_id"),
		authzsql.Ref("kind.project_id"),
		authzsql.Param(5),
		authzsql.GroupIDsColumn(authzsql.Table("kind")),
	)
	query := `SELECT f.id, f.kind, COALESCE(f.formula->>'resultKind',''), COALESCE((
		SELECT jsonb_agg(o.id) FROM field_options o WHERE (o.tenant_id, o.project_id, o.type_id, o.field_id)
			= (f.tenant_id, f.project_id, f.type_id, f.id)), '[]'::jsonb)
		FROM field_defs f JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (f.tenant_id, f.project_id, f.type_id)
		WHERE (f.tenant_id, f.project_id, f.type_id) = ($1, $2, $3) AND f.id = ANY($4::text[])
		AND ($6::boolean OR cardinality(kind.read_group_ids) = 0 OR ` + groupGrant + `)`
	rows, err := access.tx.QueryContext(ctx, query, access.caller.Subject.TenantID(), access.projectID, typeID, fieldIDs, access.memberID(), access.admin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	fields := make(map[string]configengine.RecordFilterField, len(fieldIDs))
	for rows.Next() {
		var id, resultKind string
		var field configengine.RecordFilterField
		var options []byte
		if err := rows.Scan(&id, &field.Kind, &resultKind, &options); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(options, &field.Options); err != nil {
			return nil, err
		}
		if field.Kind == formulaFieldKind {
			field.Formula = true
			if isFormulaResultKind(resultKind) {
				field.Kind = resultKind
			}
		}
		fields[id] = field
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return fields, nil
}

// Business line directory loading for saved tree view business line filters.

type businessLineDef struct {
	ID         string
	Name       string
	ParentID   string
	Position   int
	Active     bool
	RoutingKey string
}

type businessLineDirectory struct {
	Revision int64
	Items    []businessLineDef
}

func (filter *BusinessLineFilter) usesDirectory() bool {
	return filter != nil && (len(filter.RoutingKeys) != 0 || filter.IncludeDescendants)
}

func (filter *BusinessLineFilter) matchingLineIDs(directory businessLineDirectory) []string {
	if !filter.usesDirectory() {
		return filter.LineIDs
	}
	selected := make(map[string]bool, len(directory.Items))
	ids := make([]string, 0)
	for _, line := range directory.Items {
		if slices.Contains(filter.LineIDs, line.ID) || slices.Contains(filter.RoutingKeys, line.RoutingKey) ||
			(filter.IncludeDescendants && selected[line.ParentID]) {
			selected[line.ID] = true
			ids = append(ids, line.ID)
		}
	}
	return ids
}

func readBusinessLineDirectory(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (businessLineDirectory, error) {
	var spaceID string
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`, tenantID, projectID).Scan(&spaceID); err != nil {
		return businessLineDirectory{}, err
	}
	result := businessLineDirectory{Items: []businessLineDef{}}
	err := tx.QueryRowContext(ctx, `SELECT revision FROM space_business_line_directories WHERE (tenant_id, space_id) = ($1, $2)`, tenantID, spaceID).Scan(&result.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return businessLineDirectory{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, name, COALESCE(parent_id, ''), sort_position, active, COALESCE(routing_key, '')
		FROM space_business_lines WHERE (tenant_id, space_id) = ($1, $2)`, tenantID, spaceID)
	if err != nil {
		return businessLineDirectory{}, err
	}
	definitions, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (businessLineDef, error) {
		var item businessLineDef
		err := row.Scan(&item.ID, &item.Name, &item.ParentID, &item.Position, &item.Active, &item.RoutingKey)
		return item, err
	})
	if err != nil {
		return businessLineDirectory{}, err
	}
	result.Items, err = orderBusinessLineTree(definitions)
	return result, err
}

func orderBusinessLineTree(definitions []businessLineDef) ([]businessLineDef, error) {
	if len(definitions) > maxBusinessLines {
		return nil, errs.Invalid("invalid_business_line_directory", "一个空间最多配置 2000 条业务线")
	}
	children := make(map[string][]businessLineDef)
	ids := make(map[string]bool, len(definitions))
	for _, definition := range definitions {
		ids[definition.ID] = true
		children[definition.ParentID] = append(children[definition.ParentID], definition)
	}
	for parentID, siblings := range children {
		if parentID != "" && !ids[parentID] {
			return nil, errs.Invalid("invalid_business_line_directory", "业务线上级须属于当前目录")
		}
		slices.SortFunc(siblings, func(a, b businessLineDef) int {
			return cmp.Or(cmp.Compare(a.Position, b.Position), cmp.Compare(a.ID, b.ID))
		})
	}
	result := make([]businessLineDef, 0, len(definitions))
	var appendChildren func(string, int) error
	appendChildren = func(parentID string, depth int) error {
		if len(children[parentID]) != 0 && depth > maxBusinessLineDepth {
			return errs.Invalid("invalid_business_line_directory", "业务线最多嵌套 32 层")
		}
		for _, child := range children[parentID] {
			result = append(result, child)
			if err := appendChildren(child.ID, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	return result, appendChildren("", 1)
}

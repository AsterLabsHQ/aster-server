package views

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func loadRecordFilterFields(ctx context.Context, access readAccess, typeID string, fieldIDs []string) (map[string]configengine.RecordFilterField, error) {
	fields := make(map[string]configengine.RecordFilterField, len(fieldIDs))
	configengine.AllowRecordFilterProperties(fields, "")
	if len(fieldIDs) == 0 {
		return fields, nil
	}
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
		SELECT jsonb_agg(jsonb_build_object('id', o.id, 'parentId', COALESCE(o.parent_id, '')) ORDER BY o.position, o.id)
		FROM field_options o WHERE (o.tenant_id, o.project_id, o.type_id, o.field_id)
			= (f.tenant_id, f.project_id, f.type_id, f.id)), '[]'::jsonb)
		FROM field_defs f JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (f.tenant_id, f.project_id, f.type_id)
		WHERE (f.tenant_id, f.project_id, f.type_id) = ($1, $2, $3) AND f.id = ANY($4::text[])
		AND ($6::boolean OR cardinality(kind.read_group_ids) = 0 OR ` + groupGrant + `)`
	rows, err := access.tx.QueryContext(ctx, query, access.caller.Subject.TenantID(), access.projectID, typeID, fieldIDs, access.memberID(), access.admin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, resultKind string
		var field configengine.RecordFilterField
		var options []byte
		if err := rows.Scan(&id, &field.Kind, &resultKind, &options); err != nil {
			return nil, err
		}
		var optionEntries []struct {
			ID       string `json:"id"`
			ParentID string `json:"parentId"`
		}
		if err := json.Unmarshal(options, &optionEntries); err != nil {
			return nil, err
		}
		for _, opt := range optionEntries {
			field.Options = append(field.Options, opt.ID)
			if opt.ParentID != "" {
				if field.OptionParents == nil {
					field.OptionParents = make(map[string]string)
				}
				field.OptionParents[opt.ID] = opt.ParentID
			}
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

func readBusinessLineDirectory(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (viewsquery.BusinessLineDirectory, error) {
	var spaceID string
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`, tenantID, projectID).Scan(&spaceID); err != nil {
		return viewsquery.BusinessLineDirectory{}, err
	}
	result := viewsquery.BusinessLineDirectory{Items: []viewsquery.BusinessLineDef{}}
	err := tx.QueryRowContext(ctx, `SELECT revision FROM space_business_line_directories WHERE (tenant_id, space_id) = ($1, $2)`, tenantID, spaceID).Scan(&result.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return viewsquery.BusinessLineDirectory{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, name, COALESCE(parent_id, ''), sort_position, active, COALESCE(routing_key, '')
		FROM space_business_lines WHERE (tenant_id, space_id) = ($1, $2)`, tenantID, spaceID)
	if err != nil {
		return viewsquery.BusinessLineDirectory{}, err
	}
	definitions, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (viewsquery.BusinessLineDef, error) {
		var item viewsquery.BusinessLineDef
		err := row.Scan(&item.ID, &item.Name, &item.ParentID, &item.Position, &item.Active, &item.RoutingKey)
		return item, err
	})
	if err != nil {
		return viewsquery.BusinessLineDirectory{}, err
	}
	result.Items, err = orderBusinessLineTree(definitions)
	return result, err
}

func orderBusinessLineTree(definitions []viewsquery.BusinessLineDef) ([]viewsquery.BusinessLineDef, error) {
	if len(definitions) > maxBusinessLines {
		return nil, errs.Invalid("invalid_business_line_directory", "一个空间最多配置 2000 条业务线")
	}
	children := make(map[string][]viewsquery.BusinessLineDef)
	ids := make(map[string]bool, len(definitions))
	for _, definition := range definitions {
		ids[definition.ID] = true
		children[definition.ParentID] = append(children[definition.ParentID], definition)
	}
	for parentID, siblings := range children {
		if parentID != "" && !ids[parentID] {
			return nil, errs.Invalid("invalid_business_line_directory", "业务线上级须属于当前目录")
		}
		slices.SortFunc(siblings, func(a, b viewsquery.BusinessLineDef) int {
			return cmp.Or(cmp.Compare(a.Position, b.Position), cmp.Compare(a.ID, b.ID))
		})
	}
	result := make([]viewsquery.BusinessLineDef, 0, len(definitions))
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

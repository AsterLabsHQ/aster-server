package workitem

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const maxFilterTagValues = 20

func invalidRecordFilter(message string) error {
	return errs.Invalid("invalid_record_filter", message)
}

func combinedRecordQueryFilter(saved, requested *workitemquery.RecordQueryFilter) *workitemquery.RecordQueryFilter {
	if saved == nil {
		return requested
	}
	if requested == nil {
		return saved
	}
	return &workitemquery.RecordQueryFilter{All: []workitemquery.RecordQueryFilter{*saved, *requested}}
}

func loadRecordFilterFields(ctx context.Context, access readAccess, typeIDs []string, fieldIDs []string) (map[string]configengine.RecordFilterField, error) {
	fields := make(map[string]configengine.RecordFilterField, len(fieldIDs))
	configengine.AllowRecordFilterProperties(fields, "")
	if len(fieldIDs) == 0 {
		return fields, nil
	}
	if len(typeIDs) != 1 {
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
	rows, err := access.tx.QueryContext(ctx, query, access.tenantID(), access.projectID, typeIDs[0], fieldIDs, access.memberID(), access.admin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, resultKind string
		field := configengine.RecordFilterField{MaxTagValues: maxFilterTagValues}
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
		if field.Kind == workitemquery.FormulaFieldKind {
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

// extractFlatAndLeaves detects whether compiled native filter nodes form a pure
// conjunction (a single leaf or a tree of nested `all` groups containing only
// leaves and `true` nodes). Flat conjunctions execute with short-circuiting
// `NOT EXISTS` in PostgreSQL without building multi-level rollup CTEs.
func extractFlatAndLeaves(nodes []configengine.CompiledRecordFilterNode) ([]configengine.CompiledRecordFilterNode, bool) {
	if len(nodes) == 0 {
		return nil, false
	}
	leaves := make([]configengine.CompiledRecordFilterNode, 0, len(nodes))
	for _, n := range nodes {
		switch n.Op {
		case "all", "true":
			continue
		case "leaf":
			if n.Formula {
				return nil, false
			}
			leaves = append(leaves, n)
		default:
			return nil, false
		}
	}
	return leaves, true
}

// Business line directory & filter helpers.
type businessLineDef struct {
	ID         string
	ParentID   string
	RoutingKey string
	Position   int
	Active     bool
}

type businessLineDirectory struct {
	Revision int64
	Items    []businessLineDef
}

func businessLineFilterUsesDirectory(filter *workitemquery.BusinessLineFilter) bool {
	return filter != nil && (len(filter.RoutingKeys) != 0 || filter.IncludeDescendants)
}

func businessLineFilterMatchingIDs(filter *workitemquery.BusinessLineFilter, directory businessLineDirectory) []string {
	if !businessLineFilterUsesDirectory(filter) {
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
	var revision int64
	if err := tx.QueryRowContext(ctx, `SELECT p.space_id, COALESCE(d.revision, 0)
		FROM projects p
		LEFT JOIN space_business_line_directories d ON (d.tenant_id, d.space_id) = (p.tenant_id, p.space_id)
		WHERE (p.tenant_id, p.id) = ($1, $2)`, tenantID, projectID).Scan(&spaceID, &revision); err != nil {
		return businessLineDirectory{}, err
	}
	if revision == 0 {
		return businessLineDirectory{Revision: 0, Items: []businessLineDef{}}, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, COALESCE(parent_id, ''), COALESCE(routing_key, ''), sort_position, active
		FROM space_business_lines WHERE (tenant_id, space_id) = ($1, $2) ORDER BY sort_position, id`, tenantID, spaceID)
	if err != nil {
		return businessLineDirectory{}, err
	}
	definitions, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (businessLineDef, error) {
		var item businessLineDef
		err := row.Scan(&item.ID, &item.ParentID, &item.RoutingKey, &item.Position, &item.Active)
		return item, err
	})
	if err != nil {
		return businessLineDirectory{}, err
	}
	ordered, err := orderBusinessLineTree(definitions)
	if err != nil {
		return businessLineDirectory{}, err
	}
	return businessLineDirectory{Revision: revision, Items: ordered}, nil
}

func orderBusinessLineTree(definitions []businessLineDef) ([]businessLineDef, error) {
	if len(definitions) > workitemquery.MaxBusinessLines {
		return nil, errs.Invalid("invalid_business_line_directory", "空间最多配置 2000 条业务线")
	}
	byID := make(map[string]businessLineDef, len(definitions))
	children := make(map[string][]string, len(definitions))
	for _, line := range definitions {
		byID[line.ID] = line
		children[line.ParentID] = append(children[line.ParentID], line.ID)
	}
	for parent := range children {
		slices.SortFunc(children[parent], func(a, b string) int {
			return cmp.Or(cmp.Compare(byID[a].Position, byID[b].Position), cmp.Compare(a, b))
		})
	}
	ordered := make([]businessLineDef, 0, len(definitions))
	var visit func(parent string, depth int) error
	visit = func(parent string, depth int) error {
		if depth > workitemquery.MaxBusinessLineDepth {
			return errs.Invalid("invalid_business_line_directory", "业务线层级最多 32 层")
		}
		for _, id := range children[parent] {
			ordered = append(ordered, byID[id])
			if err := visit(id, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit("", 1); err != nil {
		return nil, err
	}
	return ordered, nil
}

// Pure field value validation helpers.
func validDefinitionIDs(ids []string, maxCount int) bool {
	return validate.ValidDefinitionIDs(ids, maxCount)
}

func validRecordIDs(ids []string, maxCount int) bool {
	if len(ids) > maxCount {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !ValidWorkItemID(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func configText(text string, limit int) bool { return validate.FilterText(text, limit) }

type fieldDateRange = validate.FieldDateRange

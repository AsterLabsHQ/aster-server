package workitem

import (
	"context"
	"database/sql"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/statussql"
)

const (
	maxRecordQueryOffset = 1_000_000
	maxRecordGroups      = 1000
	maxRecordSelection   = 5000
)

type recordWindow struct {
	ids []string
	// total is known without another count when a formula decides the result.
	total *int64
	// position is absent when the wanted record is not in the result.
	position *int64
}

// windowPage reads the rows at fixed positions of the result, for a list that
// scrolls to any row.
func (plan projectRecordQuery) windowPage(ctx context.Context, input workitemquery.RecordQueryInput, configRevision int64) (workitemquery.RecordQueryPage, error) {
	offset := 0
	if input.Offset != nil {
		offset = *input.Offset
	}
	window, err := plan.window(ctx, offset, input.Limit, input.PositionOf)
	if err != nil {
		return workitemquery.RecordQueryPage{}, err
	}
	rows, err := readFormulaQueryRows(ctx, plan.access, window.ids, recordQueryFields(input, plan.view), true)
	if err != nil {
		return workitemquery.RecordQueryPage{}, err
	}
	page := workitemquery.RecordQueryPage{Items: make([]workitemquery.RecordQueryItem, 0, len(rows)),
		ConfigRevision: configRevision, ViewRevision: plan.viewRevision, Position: window.position}
	if input.IncludeTotal {
		page.Total = window.total
	}
	for _, row := range rows {
		row.CanEdit = plan.access.canEdit
		page.Items = append(page.Items, row.RecordQueryItem)
	}
	return page, nil
}

func (plan projectRecordQuery) window(ctx context.Context, offset, limit int, positionOf string) (recordWindow, error) {
	var window recordWindow
	if plan.formulaPlan != nil {
		ids, err := plan.formulaRecordIDs(ctx)
		if err != nil {
			return recordWindow{}, err
		}
		total := int64(len(ids))
		window.total = &total
		if at := slices.Index(ids, positionOf); at >= 0 {
			position := int64(at)
			window.position = &position
		}
		window.ids = ids[min(offset, len(ids)):min(offset+limit, len(ids))]
		return window, nil
	}
	if plan.spec.AlwaysFalse {
		return window, nil
	}
	if len(plan.sortKeys) == 0 {
		plan.sortKeys = plan.order.sortKeys()
	}
	matches, err := plan.queryMatches(ctx, &recordSortRange{offset: offset, limit: limit})
	if err != nil {
		return recordWindow{}, err
	}
	rows, err := scanSortedRecords(matches, len(plan.sortKeys))
	if err != nil {
		return recordWindow{}, err
	}
	for _, row := range rows {
		window.ids = append(window.ids, row.id)
	}
	if positionOf != "" {
		window.position, err = plan.recordPosition(ctx, positionOf)
	}
	return window, err
}

func (plan projectRecordQuery) recordPosition(ctx context.Context, recordID string) (*int64, error) {
	rows, err := plan.queryMatches(ctx, &recordSortRange{locate: recordID})
	if err != nil {
		return nil, err
	}
	found, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (int64, error) {
		var position int64
		err := row.Scan(&position)
		return position, err
	})
	if err != nil || len(found) == 0 {
		return nil, err
	}
	return &found[0], nil
}

// sortKeys expresses a basic order as ordering keys. The pages of the same order
// compare whole titles and then identifiers, so the positions must do the same.
func (order recordQueryOrder) sortKeys() []recordSortKey {
	switch order.sort {
	case workitemquery.RecordQueryCreatedAsc:
		return []recordSortKey{{Kind: "record.created_at"}, {Kind: "record.id"}}
	case workitemquery.RecordQueryTitleAsc:
		return []recordSortKey{{Kind: "record.whole_title"}, {Kind: "record.id"}}
	case workitemquery.RecordQueryTitleDesc:
		return []recordSortKey{{Kind: "record.whole_title", Descending: true}, {Kind: "record.id", Descending: true}}
	default:
		return []recordSortKey{{Kind: "record.created_at", Descending: true}}
	}
}

// GroupRecords counts the records of each group of a query.
func (s *Service) GroupRecords(ctx context.Context, caller workitemquery.Caller, projectID string, input workitemquery.RecordGroupInput) (workitemquery.RecordGroupResult, error) {
	var result workitemquery.RecordGroupResult
	var query workitemquery.RecordQueryInput
	if input.Query != nil {
		query = *input.Query
	}
	limit, truncate := maxRecordGroups, input.Limit != 0
	if truncate {
		limit = input.Limit
	}
	search, valid := normalizeRecordQuerySearch(input.Search)
	if !valid || limit < 1 || limit > maxRecordGroups {
		return result, errs.Invalid("invalid_record_group", "搜索词最多 200 字，分组数量须为 1 至 1000")
	}
	// A basic order replaces the sorts of the query and of its saved view. A
	// formula sort would limit the number of items without changing a count.
	query.Sort, query.FieldSorts, query.FormulaSort = workitemquery.RecordQueryCreatedDesc, nil, nil
	err := s.readRecordSet(ctx, caller, projectID, &query, func(plan projectRecordQuery, configRevision int64) error {
		result = workitemquery.RecordGroupResult{ConfigRevision: configRevision, ViewRevision: plan.viewRevision, Groups: []workitemquery.RecordGroup{}}
		key, err := plan.groupKey(ctx, input.GroupBy)
		if err != nil || plan.spec.AlwaysFalse {
			return err
		}
		if search != "" && key.Kind != "tags" {
			return errs.Invalid("invalid_record_group", "只有标签字段的分组可以搜索")
		}
		// Two rows count the unreadable records, and one row tells about more groups.
		grouping := recordSortRange{groups: true, limit: limit + 3, search: search}
		if plan.formulaPlan != nil {
			grouping.ids, err = plan.formulaRecordIDs(ctx)
			if err != nil || len(grouping.ids) == 0 {
				return err
			}
		}
		plan.sortKeys = []recordSortKey{key}
		if err := plan.countGroups(ctx, grouping, &result); err != nil {
			return err
		}
		if len(result.Groups) > limit {
			if !truncate {
				return errs.Invalid("too_many_record_groups", "分组超过 1000 个，请缩小查询范围")
			}
			result.Groups, result.HasMore = result.Groups[:limit], true
		}
		if key.Kind != "record.status" {
			return nil
		}
		return plan.nameStatusGroups(ctx, result.Groups)
	})
	if err != nil {
		return workitemquery.RecordGroupResult{}, err
	}
	return result, nil
}

// readRecordSet plans a query without paging members in a read transaction.
func (s *Service) readRecordSet(ctx context.Context, caller workitemquery.Caller, projectID string, query *workitemquery.RecordQueryInput,
	read func(plan projectRecordQuery, configRevision int64) error,
) error {
	if s == nil || s.tx == nil {
		return platformdb.ErrNilDB
	}
	var input workitemquery.RecordQueryInput
	if query != nil {
		input = *query
	}
	if err := normalizeRecordQuery(&input); err != nil {
		return err
	}
	if input.Cursor != "" || input.Windowed() {
		return errs.Invalid("invalid_record_query", "此查询不能指定分页位置")
	}
	return s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, configRevision, err := authorizeProjectRead(ctx, tx, caller, projectID)
		if err != nil {
			return err
		}
		plan, err := prepareProjectRecordQuery(ctx, access, input, true, false)
		if err != nil {
			return err
		}
		return read(plan, configRevision)
	})
}

func (plan projectRecordQuery) groupKey(ctx context.Context, by workitemquery.RecordGroupBy) (recordSortKey, error) {
	if by.FieldID == "" {
		switch by.Property {
		case "status", "type", "assignee":
			return recordSortKey{Kind: "record." + by.Property}, nil
		}
		return recordSortKey{}, errs.Invalid("invalid_record_group", "请按状态、类型、负责人或一个字段分组")
	}
	if by.Property != "" || !workitemquery.ConfigIdentifier.MatchString(by.FieldID) {
		return recordSortKey{}, errs.Invalid("invalid_record_group", "请按状态、类型、负责人或一个字段分组")
	}
	if len(plan.typeIDs) != 1 {
		return recordSortKey{}, errs.Invalid("record_group_requires_type", "按字段分组时必须选择一个工作项类型")
	}
	fields, err := loadRecordFilterFields(ctx, plan.access, plan.typeIDs, []string{by.FieldID})
	if err != nil {
		return recordSortKey{}, err
	}
	switch field := fields[by.FieldID]; field.Kind {
	case "select", "multi_select", "member", "multi_member", "boolean", "tags":
		if !field.Formula {
			return recordSortKey{Kind: field.Kind, FieldID: by.FieldID, TypeID: plan.typeIDs[0]}, nil
		}
	}
	return recordSortKey{}, errs.Invalid("invalid_record_group", "分组字段须属于当前工作项类型，并且是选项、成员、标签或布尔字段")
}

// nameStatusGroups reads the statuses from the latest workflow version that has
// an item in them, because the published workflow can lack a status. Workflows
// of items that the caller cannot see must not give a name.
func (plan projectRecordQuery) nameStatusGroups(ctx context.Context, groups []workitemquery.RecordGroup) error {
	byStatus := make(map[string]*workitemquery.RecordGroup, len(groups))
	ids := make([]string, 0, len(groups))
	for i, group := range groups {
		if group.Key != nil {
			byStatus[*group.Key] = &groups[i]
			ids = append(ids, *group.Key)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)
	rows, err := plan.access.tx.QueryContext(ctx, `SELECT DISTINCT ON (r.status) r.status, definition->>'name', definition->>'category', `+statussql.Color+`
		FROM (SELECT DISTINCT r.tenant_id, r.project_id, r.status, r.type_id, r.flow_key, r.flow_config_revision FROM records r
			WHERE (r.tenant_id, r.project_id) = ($1, $2) AND r.status = ANY($3::text[])
				AND (cardinality($6::text[]) = 0 OR r.type_id = ANY($6::text[])) AND `+visible+`) r
		JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
			= ($1, $2, r.flow_config_revision, r.type_id, r.flow_key)
		CROSS JOIN LATERAL jsonb_array_elements(flow.snapshot->'statuses') AS definition
		WHERE definition->>'id' = r.status
		ORDER BY r.status, r.flow_config_revision DESC, r.type_id, r.flow_key`,
		plan.access.tenantID(), plan.access.projectID, ids, plan.access.memberID(), plan.access.admin, sliceOrEmpty(plan.typeIDs))
	if err != nil {
		return err
	}
	_, err = platformdb.ScanRows(rows, func(row platformdb.RowScanner) (struct{}, error) {
		var id, name, category, color string
		if err := row.Scan(&id, &name, &category, &color); err != nil {
			return struct{}{}, err
		}
		byStatus[id].StatusName, byStatus[id].StatusCategory, byStatus[id].StatusColor = name, category, color
		return struct{}{}, nil
	})
	return err
}

func (plan projectRecordQuery) countGroups(ctx context.Context, grouping recordSortRange, result *workitemquery.RecordGroupResult) error {
	rows, err := plan.queryMatches(ctx, &grouping)
	if err != nil {
		return err
	}
	_, err = platformdb.ScanRows(rows, func(row platformdb.RowScanner) (struct{}, error) {
		var readable bool
		var group workitemquery.RecordGroup
		if err := row.Scan(&result.Total, &readable, &group.Key, &group.Count); err != nil {
			return struct{}{}, err
		}
		if readable {
			result.Groups = append(result.Groups, group)
		} else {
			result.Unreadable += group.Count
		}
		return struct{}{}, nil
	})
	return err
}

// SelectRecords reads the identifiers and revisions of the records at a range
// of positions, so that a batch command can act on rows that were not loaded.
func (s *Service) SelectRecords(ctx context.Context, caller workitemquery.Caller, projectID string, input workitemquery.RecordSelectionInput) (workitemquery.RecordSelection, error) {
	if input.Limit == 0 {
		input.Limit = maxRecordSelection
	}
	if input.Limit < 1 || input.Limit > maxRecordSelection || input.Offset < 0 || input.Offset > maxRecordQueryOffset {
		return workitemquery.RecordSelection{}, errs.Invalid("invalid_record_query", "每次可从 0 至 1000000 的位置起选择 1 至 5000 条工作项")
	}
	var selection workitemquery.RecordSelection
	err := s.readRecordSet(ctx, caller, projectID, input.Query, func(plan projectRecordQuery, configRevision int64) error {
		selection = workitemquery.RecordSelection{ConfigRevision: configRevision, ViewRevision: plan.viewRevision, Items: []workitemquery.RecordSelectionItem{}}
		window, err := plan.window(ctx, input.Offset, input.Limit, "")
		if err != nil {
			return err
		}
		if window.total != nil {
			selection.Total = *window.total
		} else if selection.Total, err = plan.countRecords(ctx); err != nil {
			return err
		}
		revisions, err := plan.access.loadWorkItemRevisions(ctx, window.ids)
		if err != nil {
			return err
		}
		for _, id := range window.ids {
			revision := revisions[id]
			if revision == "" {
				return invisibleRecord()
			}
			selection.Items = append(selection.Items, workitemquery.RecordSelectionItem{ID: id, WorkItemRevision: revision})
		}
		return nil
	})
	if err != nil {
		return workitemquery.RecordSelection{}, err
	}
	return selection, nil
}

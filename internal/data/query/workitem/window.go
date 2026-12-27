package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/statussql"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const (
	maxRecordQueryOffset = workitemquery.MaxRecordQueryOffset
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
	items, err := plan.windowItems(ctx, window.ids, input)
	if err != nil {
		return workitemquery.RecordQueryPage{}, err
	}
	page := workitemquery.RecordQueryPage{Items: items,
		ConfigRevision: configRevision, ViewRevision: plan.viewRevision, Position: window.position}
	if input.IncludeTotal {
		page.Total = window.total
	}
	return page, nil
}

func (plan projectRecordQuery) windowItems(ctx context.Context, ids []string, input workitemquery.RecordQueryInput) ([]workitemquery.RecordQueryItem, error) {
	rows, err := readFormulaQueryRows(ctx, plan.access, ids, recordQueryFields(input, plan.view), true)
	if err != nil {
		return nil, err
	}
	items := make([]workitemquery.RecordQueryItem, len(rows))
	for i, row := range rows {
		row.CanEdit = plan.access.canEdit
		items[i] = row.RecordQueryItem
	}
	return items, nil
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

// GroupRecords reads summaries and the requested cards in one snapshot.
func (s *Service) GroupRecords(ctx context.Context, caller workitemquery.Caller, projectID string, input workitemquery.RecordGroupInput) (workitemquery.RecordGroupResult, error) {
	var result workitemquery.RecordGroupResult
	if caller.Subject.Kind() == authz.Installation || caller.Subject.Kind() == authz.Delegated {
		return result, errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	if caller.Subject.Kind() != authz.Member {
		return result, projectNotFound()
	}
	if !input.ValidSwimlane() {
		return result, errs.Invalid("invalid_record_group", "仅状态列可按负责人或单选字段划分泳道")
	}
	if !input.ValidWindows() {
		return result, errs.Invalid("invalid_record_group", "请按状态指定有效且不重复的看板窗口，最多 25 个窗口，每个最多 50 条，合计最多 200 条")
	}
	var query workitemquery.RecordQueryInput
	if input.Query != nil {
		query = *input.Query
	}
	limit, truncate := workitemquery.MaxRecordGroups, input.Limit != 0
	if truncate {
		limit = input.Limit
	}
	search, valid := normalizeRecordQuerySearch(input.Search)
	if !valid || limit < 1 || limit > workitemquery.MaxRecordGroups {
		return result, errs.Invalid("invalid_record_group", "搜索词最多 200 字，分组数量须为 1 至 1000")
	}
	// Counts alone need no sort, including a saved formula sort with a candidate cap.
	if len(input.Windows) == 0 {
		query.Sort, query.FieldSorts, query.FormulaSort = workitemquery.RecordQueryCreatedDesc, nil, nil
	}
	query.FieldIDs = input.FieldIDs
	err := s.readRecordSet(ctx, caller, projectID, &query, func(plan projectRecordQuery, configRevision int64) error {
		result = workitemquery.RecordGroupResult{ConfigRevision: configRevision, ViewRevision: plan.viewRevision, Groups: []workitemquery.RecordGroup{}}
		key, err := plan.groupKey(ctx, input.GroupBy, false)
		if err != nil {
			return err
		}
		if search != "" && key.Kind != "tags" {
			return errs.Invalid("invalid_record_group", "只有标签字段的分组可以搜索")
		}
		keys := []recordSortKey{key}
		grouping := recordSortRange{groups: true, limit: limit, search: search, windows: input.Windows}
		for _, window := range input.Windows {
			result.Windows = append(result.Windows, workitemquery.RecordGroupPage{
				StatusID: window.StatusID, LaneKey: window.LaneKey, Offset: window.Offset, Items: []workitemquery.RecordGroupCard{},
			})
		}
		if input.SwimlaneBy != nil {
			lane, err := plan.groupKey(ctx, *input.SwimlaneBy, true)
			if err != nil {
				return err
			}
			keys = append(keys, lane)
		}
		board := plan.view.Board
		withLimits := key.Kind == "record.status" && plan.view.Mode == "board" && board.HasLimits()
		if withLimits {
			for _, column := range board.ColumnLimits {
				grouping.limitedStatuses = append(grouping.limitedStatuses, column.StatusID)
			}
		}
		if err := plan.countGroups(ctx, grouping, keys, &result); err != nil {
			return err
		}
		if withLimits {
			result.ApplyColumnLimits(board.ColumnLimits)
		}
		result.TrimGroups(limit)
		if result.HasMore && !truncate {
			return errs.Invalid("too_many_record_groups", "分组超过 1000 个，请缩小查询范围")
		}
		if key.Kind != "record.status" {
			return nil
		}
		if err := plan.nameStatusGroups(ctx, result.Groups); err != nil {
			return err
		}
		return s.fillWindows(ctx, plan, query, result)
	})
	if err != nil {
		return workitemquery.RecordGroupResult{}, err
	}
	return result, nil
}

func (s *Service) fillWindows(ctx context.Context, plan projectRecordQuery, query workitemquery.RecordQueryInput, result workitemquery.RecordGroupResult) error {
	index := make(map[string]int)
	var ids []string
	for _, page := range result.Windows {
		for _, card := range page.Items {
			id := card.Record.ID
			if _, found := index[id]; !found {
				index[id] = len(ids)
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if s.cards == nil {
		return errors.New("board card reader is not configured")
	}
	items, err := plan.windowItems(ctx, ids, query)
	if err != nil {
		return err
	}
	access := plan.access
	if err := access.completeRecords(ctx, items); err != nil {
		return err
	}
	scope := workitemtx.CardScope{
		Subject: access.caller.Subject, ProjectID: access.projectID, ConfigRevision: result.ConfigRevision,
		Admin: access.admin, Editor: access.projectEditor, GroupIDs: *access.groupAccess, Revisions: make(map[string]workitemmodel.WorkItemRevision, len(ids)),
	}
	for _, item := range items {
		scope.Revisions[item.ID] = workitemmodel.WorkItemRevision(item.WorkItemRevision)
	}
	actions, err := s.cards(ctx, access.tx, scope, ids)
	if err != nil {
		return err
	}
	for _, page := range result.Windows {
		for i := range page.Items {
			card := &page.Items[i]
			id := card.Record.ID
			action, ok := actions[id]
			if !ok {
				return invisibleRecord()
			}
			card.Record = items[index[id]]
			card.Capabilities, card.TransitionTargets = action.Capabilities, action.TransitionTargets
		}
	}
	return nil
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

func (plan projectRecordQuery) groupKey(ctx context.Context, by workitemquery.RecordGroupBy, swimlane bool) (recordSortKey, error) {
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
	field := fields[by.FieldID]
	if swimlane && !field.ValidSwimlane() {
		return recordSortKey{}, errs.Invalid("invalid_record_group", "泳道字段须为当前工作项类型中无层级的单选字段")
	}
	switch field.Kind {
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

func (plan projectRecordQuery) countGroups(ctx context.Context, grouping recordSortRange, keys []recordSortKey, result *workitemquery.RecordGroupResult) error {
	if plan.spec.AlwaysFalse {
		return nil
	}
	if plan.formulaPlan != nil {
		ids, err := plan.formulaRecordIDs(ctx)
		if err != nil || len(ids) == 0 {
			return err
		}
		grouping.ids = ids
	} else if len(grouping.windows) != 0 {
		grouping.cardOrder = plan.sortKeys
		if len(grouping.cardOrder) == 0 {
			grouping.cardOrder = plan.order.sortKeys()
		}
	}
	plan.sortKeys = keys
	rows, err := plan.queryMatches(ctx, &grouping)
	if err != nil {
		return err
	}
	if grouping.board(len(keys)) {
		return scanBoardGroups(rows, result)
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

func scanBoardGroups(rows *sql.Rows, result *workitemquery.RecordGroupResult) error {
	_, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (struct{}, error) {
		var part string
		var status, lane *string
		var count, unreadable, columnPos, lanePos int64
		var raw []byte
		if err := row.Scan(&part, &status, &lane, &count, &unreadable, &raw, &columnPos, &lanePos); err != nil {
			return struct{}{}, err
		}
		switch part {
		case "total":
			result.Total, result.Unreadable = count, unreadable
		case "column":
			result.Groups = append(result.Groups, workitemquery.RecordGroup{Key: status, Count: count})
		case "lane":
			result.Swimlanes = append(result.Swimlanes, workitemquery.RecordGroup{Key: lane, Count: count})
		case "cell":
			result.Cells = append(result.Cells, workitemquery.RecordGroupCell{StatusID: *status, LaneKey: lane, Count: count})
		case "window":
			page := &result.Windows[columnPos-1]
			page.Count = count
			if raw != nil {
				var ids []string
				if err := json.Unmarshal(raw, &ids); err != nil {
					return struct{}{}, err
				}
				for _, id := range ids {
					page.Items = append(page.Items, workitemquery.RecordGroupCard{Record: workitemquery.RecordQueryItem{ID: id}})
				}
			}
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

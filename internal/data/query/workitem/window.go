package workitem

import (
	"context"
	"database/sql"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	maxRecordQueryOffset = 1_000_000
	maxRecordGroups      = 1000
)

// windowPage reads the rows at fixed positions of the result, for a list that
// scrolls to any row.
func (plan projectRecordQuery) windowPage(ctx context.Context, input workitemquery.RecordQueryInput, configRevision int64) (workitemquery.RecordQueryPage, error) {
	page := workitemquery.RecordQueryPage{Items: []workitemquery.RecordQueryItem{}, ConfigRevision: configRevision, ViewRevision: plan.viewRevision}
	offset := 0
	if input.Offset != nil {
		offset = *input.Offset
	}
	var ids []string
	switch {
	case plan.formulaPlan != nil:
		all, err := plan.formulaRecordIDs(ctx)
		if err != nil {
			return workitemquery.RecordQueryPage{}, err
		}
		if input.IncludeTotal {
			total := int64(len(all))
			page.Total = &total
		}
		if at := slices.Index(all, input.PositionOf); at >= 0 {
			position := int64(at)
			page.Position = &position
		}
		ids = all[min(offset, len(all)):min(offset+input.Limit, len(all))]
	case !plan.spec.AlwaysFalse:
		if len(plan.sortKeys) == 0 {
			plan.sortKeys = plan.order.sortKeys()
		}
		matches, err := plan.queryMatches(ctx, &recordSortRange{offset: offset, limit: input.Limit})
		if err != nil {
			return workitemquery.RecordQueryPage{}, err
		}
		ranked, err := scanSortedRecords(matches, len(plan.sortKeys))
		if err != nil {
			return workitemquery.RecordQueryPage{}, err
		}
		for _, row := range ranked {
			ids = append(ids, row.id)
		}
		if input.PositionOf != "" {
			if page.Position, err = plan.recordPosition(ctx, input.PositionOf); err != nil {
				return workitemquery.RecordQueryPage{}, err
			}
		}
	}
	rows, err := readFormulaQueryRows(ctx, plan.access, ids, recordQueryFields(input, plan.view), true)
	if err != nil {
		return workitemquery.RecordQueryPage{}, err
	}
	for _, row := range rows {
		row.CanEdit = plan.access.canEdit
		page.Items = append(page.Items, row.RecordQueryItem)
	}
	return page, nil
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

// sortKeys expresses a basic order as ordering keys.
func (order recordQueryOrder) sortKeys() []recordSortKey {
	switch order.sort {
	case workitemquery.RecordQueryCreatedAsc:
		return []recordSortKey{{Kind: "record.created_at"}}
	case workitemquery.RecordQueryTitleAsc:
		return []recordSortKey{{Kind: "record.title"}}
	case workitemquery.RecordQueryTitleDesc:
		return []recordSortKey{{Kind: "record.title", Descending: true}}
	default:
		return []recordSortKey{{Kind: "record.created_at", Descending: true}}
	}
}

// GroupRecords counts the records of each group of a query.
func (s *Service) GroupRecords(ctx context.Context, caller workitemquery.Caller, projectID string, input workitemquery.RecordGroupInput) (workitemquery.RecordGroupResult, error) {
	if s == nil || s.tx == nil {
		return workitemquery.RecordGroupResult{}, platformdb.ErrNilDB
	}
	var query workitemquery.RecordQueryInput
	if input.Query != nil {
		query = *input.Query
	}
	if err := normalizeRecordQuery(&query); err != nil {
		return workitemquery.RecordGroupResult{}, err
	}
	if query.Cursor != "" || query.Windowed() {
		return workitemquery.RecordGroupResult{}, errs.Invalid("invalid_record_query", "分组查询不能指定分页位置")
	}
	var result workitemquery.RecordGroupResult
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, configRevision, err := authorizeProjectRead(ctx, tx, caller, projectID)
		if err != nil {
			return err
		}
		plan, err := prepareProjectRecordQuery(ctx, access, query, true, false)
		if err != nil {
			return err
		}
		result = workitemquery.RecordGroupResult{ConfigRevision: configRevision, ViewRevision: plan.viewRevision, Groups: []workitemquery.RecordGroup{}}
		key, err := plan.groupKey(ctx, input.GroupBy)
		if err != nil || plan.spec.AlwaysFalse {
			return err
		}
		grouping := recordSortRange{groups: true, limit: maxRecordGroups + 3}
		if plan.formulaPlan != nil {
			grouping.ids, err = plan.formulaRecordIDs(ctx)
			if err != nil || len(grouping.ids) == 0 {
				return err
			}
		}
		plan.sortKeys = []recordSortKey{key}
		return plan.countGroups(ctx, grouping, &result)
	})
	if err != nil {
		return workitemquery.RecordGroupResult{}, err
	}
	return result, nil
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
	case "select", "multi_select", "member", "multi_member", "boolean":
		if !field.Formula {
			return recordSortKey{Kind: field.Kind, FieldID: by.FieldID, TypeID: plan.typeIDs[0]}, nil
		}
	}
	return recordSortKey{}, errs.Invalid("invalid_record_group", "分组字段须属于当前工作项类型，并且是选项、成员或布尔字段")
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
	if err == nil && len(result.Groups) > maxRecordGroups {
		return errs.Invalid("too_many_record_groups", "分组超过 1000 个，请缩小查询范围")
	}
	return err
}

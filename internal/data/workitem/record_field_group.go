package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

// UpdateRecordFieldGroup updates one group of a compound field under the record lock
// without requiring a work-item revision, then delegates to the ordinary update path.
func (s *Service) UpdateRecordFieldGroup(
	ctx context.Context,
	actor workitembiz.Actor,
	projectID, recordID string,
	input workitembiz.UpdateRecordFieldGroupInput,
) (workitembiz.Record, error) {
	if actor.IsApplication() {
		return workitembiz.Record{}, applicationOperationForbidden()
	}
	expectedCells, err := normalizeRecordFieldGroupInput(input)
	if err != nil {
		return workitembiz.Record{}, err
	}
	var result workitembiz.Record
	run := func(sharedLock bool) error {
		return s.writeOrdinaryProjectRecord(ctx, actor, projectID, applicationScopeWorkItemsWrite, sharedLock, func(tx *sql.Tx, configRevision int64) error {
			access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
			if err != nil {
				return err
			}
			if sharedLock {
				if err := access.lockOrdinaryRecordWrite(ctx, recordID); err != nil {
					return err
				}
			}
			if err := access.requireVisible(ctx, recordID); err != nil {
				return err
			}
			before, err := access.fullRecord(ctx, recordID)
			if err != nil {
				return err
			}
			action, err := access.loadRecordActionAccess(ctx, before.ID)
			if err != nil {
				return err
			}
			if err := action.require(ctx, access, before, action.policy.Update, true); err != nil {
				return err
			}
			if err := requireRecordMutable(before); err != nil {
				return err
			}
			if err := access.checkFieldWrites(ctx, before, map[string]json.RawMessage{input.FieldID: json.RawMessage("null")}); err != nil {
				return err
			}
			field, err := recordFieldKind(ctx, tx, actor.TenantID(), projectID, before.TypeID, input.FieldID)
			if err != nil {
				return err
			}
			if field.Kind != compoundFieldKind {
				return invalid("field_is_not_compound", "该字段不是复合字段")
			}
			nextValue, err := applyCompoundFieldGroupMutation(before.Values[input.FieldID], input, expectedCells)
			if err != nil {
				return err
			}
			update := recordUpdate{
				UpdateRecordTxInput: workitemtx.UpdateRecordTxInput{
					Values:   map[string]json.RawMessage{input.FieldID: nextValue},
					Revision: before.Revision,
				},
				sharedProjectLock: sharedLock,
			}
			result, err = s.updateRecordInTransaction(ctx, access, configRevision, recordID, update, false)
			if err == nil {
				result.WorkItemRevision, err = access.workItemRevision(ctx, result.ID, authzsql.NotDeleted)
			}
			return err
		})
	}
	err = run(true)
	if errors.Is(err, errFieldsRequireExclusiveProject) {
		// End the shared-lock transaction before acquiring the exclusive project lock.
		err = run(false)
	}
	if err != nil {
		return workitembiz.Record{}, err
	}
	return result, nil
}

func normalizeRecordFieldGroupInput(input workitembiz.UpdateRecordFieldGroupInput) (map[string]json.RawMessage, error) {
	if !workitembiz.ConfigIdentifier.MatchString(input.FieldID) {
		return nil, invalid("invalid_record_field_group", "请指定有效的复合字段标识")
	}
	switch input.Action {
	case workitembiz.RecordFieldGroupAppend:
		if input.Index != nil || len(input.Expected) != 0 || len(input.Group) == 0 {
			return nil, invalid("invalid_record_field_group", "追加分组时仅需提供新的分组内容，不能指定序号或原值")
		}
		if _, err := workitembiz.ParseCompoundGroupCells(input.Group, false); err != nil {
			return nil, err
		}
		return nil, nil
	case workitembiz.RecordFieldGroupReplace:
		if input.Index == nil || *input.Index < 0 || len(input.Expected) == 0 || len(input.Group) == 0 {
			return nil, invalid("invalid_record_field_group", "替换分组时须提供非负序号、原分组内容和新分组内容")
		}
		expected, err := workitembiz.ParseCompoundGroupCells(input.Expected, true)
		if err != nil {
			return nil, err
		}
		if _, err := workitembiz.ParseCompoundGroupCells(input.Group, false); err != nil {
			return nil, err
		}
		return expected, nil
	case workitembiz.RecordFieldGroupRemove:
		if input.Index == nil || *input.Index < 0 || len(input.Expected) == 0 || len(input.Group) != 0 {
			return nil, invalid("invalid_record_field_group", "删除分组时须提供非负序号和原分组内容，不能提供新分组内容")
		}
		return workitembiz.ParseCompoundGroupCells(input.Expected, true)
	default:
		return nil, invalid("invalid_record_field_group", "操作须为 append、replace 或 remove")
	}
}

func applyCompoundFieldGroupMutation(
	current json.RawMessage,
	input workitembiz.UpdateRecordFieldGroupInput,
	expectedCells map[string]json.RawMessage,
) (json.RawMessage, error) {
	var rows []json.RawMessage
	if len(current) != 0 && !recordValueCleared(current) {
		if err := json.Unmarshal(current, &rows); err != nil {
			return nil, err
		}
	}
	switch input.Action {
	case workitembiz.RecordFieldGroupAppend:
		nextRows := make([]json.RawMessage, len(rows)+1)
		copy(nextRows, rows)
		nextRows[len(rows)] = input.Group
		return json.Marshal(nextRows)
	case workitembiz.RecordFieldGroupReplace, workitembiz.RecordFieldGroupRemove:
		idx := *input.Index
		if idx < 0 || idx >= len(rows) {
			return nil, conflict("field_group_changed", "复合字段分组已变更，请刷新后重试")
		}
		storedCells, err := workitembiz.ParseCompoundGroupCells(rows[idx], true)
		if err != nil || !maps.EqualFunc(storedCells, expectedCells, jsonValuesEqual) {
			return nil, conflict("field_group_changed", "复合字段分组已变更，请刷新后重试")
		}
		if input.Action == workitembiz.RecordFieldGroupReplace {
			nextRows := slices.Clone(rows)
			nextRows[idx] = input.Group
			return json.Marshal(nextRows)
		}
		nextRows := slices.Delete(slices.Clone(rows), idx, idx+1)
		if len(nextRows) == 0 {
			return json.RawMessage("null"), nil
		}
		return json.Marshal(nextRows)
	default:
		return nil, invalid("invalid_record_field_group", "操作须为 append、replace 或 remove")
	}
}

package model

import (
	"encoding/json"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

// A non-nil Set holds the exact JSON value, including an explicit null.
type RecordBatchFieldChange struct {
	Set    json.RawMessage `json:"set,omitempty"`
	Add    []string        `json:"add,omitzero"`
	Remove []string        `json:"remove,omitzero"`
}

type RecordBatchAssigneeChange struct {
	Set    []string `json:"set,omitzero"`
	Add    []string `json:"add,omitzero"`
	Remove []string `json:"remove,omitzero"`
}

// RecordBatchSprint distinguishes omission, assignment and an explicit clear.
type RecordBatchSprint struct {
	ID    string
	Clear bool
}

func (s RecordBatchSprint) Changed() bool { return s.ID != "" || s.Clear }

func (s RecordBatchSprint) MarshalJSON() ([]byte, error) {
	if s.Clear {
		return []byte("null"), nil
	}
	return json.Marshal(s.ID)
}

func (s *RecordBatchSprint) UnmarshalJSON(raw []byte) error {
	if string(raw) == "null" {
		*s = RecordBatchSprint{Clear: true}
		return nil
	}
	var id string
	if err := json.Unmarshal(raw, &id); err != nil || !ValidWorkItemID(id) {
		return invalidBatchChange()
	}
	*s = RecordBatchSprint{ID: id}
	return nil
}

func (input RecordBatchUpdateInput) SharedChanges() RecordBatchUpdateItem {
	return RecordBatchUpdateItem{Values: input.Values, AssigneeIDs: input.AssigneeIDs, Schedule: input.Schedule, SprintID: input.SprintID}
}

func invalidBatchChange() error {
	return errs.Invalid("invalid_record_batch_update", "请提交替换值，或互不重复且非空的添加、移除列表")
}

func validBatchLists(set bool, add, remove []string) bool {
	if set {
		return add == nil && remove == nil
	}
	if len(add)+len(remove) == 0 || add != nil && len(add) == 0 || remove != nil && len(remove) == 0 {
		return false
	}
	seen := make(map[string]bool, len(add)+len(remove))
	for _, list := range [][]string{add, remove} {
		for _, value := range list {
			if seen[value] {
				return false
			}
			seen[value] = true
		}
	}
	return true
}

// ValidateChanges checks the operation shape before looking up a work item.
// Limits that depend on the configured kind are reported on the field.
func (item RecordBatchUpdateItem) ValidateChanges() error {
	if item.Values != nil && len(item.Values) == 0 || len(item.Values) > 80 {
		return errs.Invalid("invalid_record_batch_update", "每条工作项须修改 1 至 80 个自定义字段")
	}
	for id, change := range item.Values {
		if !fieldConfigIdentifier.MatchString(id) {
			return errs.Invalid("invalid_fields", "字段标识无效")
		}
		if !validBatchLists(change.Set != nil, change.Add, change.Remove) {
			return invalidBatchChange()
		}
	}
	if a := item.AssigneeIDs; a != nil {
		if !validBatchLists(a.Set != nil, a.Add, a.Remove) || !validate.ValidDefinitionIDs(a.Set, len(a.Set)) ||
			!validate.ValidDefinitionIDs(a.Add, len(a.Add)) || !validate.ValidDefinitionIDs(a.Remove, len(a.Remove)) {
			return invalidBatchChange()
		}
	}
	if s := item.SprintID; s.ID != "" && (s.Clear || !ValidWorkItemID(s.ID)) {
		return errs.Invalid("invalid_record_batch_update", "迭代标识无效")
	}
	return nil
}

func applyListChange(previous, add, remove []string) []string {
	blocked := make(map[string]bool, len(remove)+len(previous))
	for _, id := range remove {
		blocked[id] = true
	}
	result := make([]string, 0, len(previous)+len(add))
	for _, list := range [][]string{previous, add} {
		for _, id := range list {
			if !blocked[id] {
				result = append(result, id)
				blocked[id] = true
			}
		}
	}
	return result
}

// Resolve computes a replacement for the existing ordinary field validator.
func (change RecordBatchFieldChange) Resolve(field configmodel.Field, previous json.RawMessage) (json.RawMessage, error) {
	if field.Kind == AttachmentFieldKind && !RecordValueCleared(change.Set) {
		return nil, errs.Invalid("batch_attachment_reference", "批量修改只能清空附件")
	}
	if change.Set != nil {
		return change.Set, nil
	}
	parse := ParseFieldIDList
	switch field.Kind {
	case "multi_select", "multi_member":
	case "tags":
		parse = ParseTagList
	default:
		return nil, errs.Invalid("invalid_field_value", "只有多选、多人员和标签字段可以添加或移除值")
	}
	for _, list := range [][]string{change.Add, change.Remove} {
		if list != nil {
			raw, err := json.Marshal(list)
			if err != nil {
				return nil, err
			}
			if _, err := parse(raw); err != nil {
				return nil, err
			}
		}
	}
	var before []string
	if len(previous) > 0 && !RecordValueCleared(previous) {
		var err error
		before, err = parse(previous)
		if err != nil {
			return nil, err
		}
	}
	after := applyListChange(before, change.Add, change.Remove)
	if len(after) == 0 && len(previous) == 0 {
		return json.RawMessage("null"), nil
	}
	raw, err := json.Marshal(after)
	if err != nil {
		return nil, err
	}
	if _, err := parse(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func (change *RecordBatchAssigneeChange) Resolve(previous []string) ([]string, error) {
	if change == nil {
		return nil, nil
	}
	if change.Set != nil {
		return NormalizeAssignees(change.Set)
	}
	for _, list := range [][]string{change.Add, change.Remove} {
		if _, err := NormalizeAssignees(list); err != nil {
			return nil, err
		}
	}
	return NormalizeAssignees(applyListChange(previous, change.Add, change.Remove))
}

func (item RecordBatchTransitionItem) ValidateEdits() error {
	if len(item.TransitionValues) > 80 || len(item.Values) > 80 || item.Values != nil && len(item.Values) == 0 {
		return errs.Invalid("invalid_fields", "普通编辑与流转表单各最多可提交 80 个字段，普通编辑不能为空")
	}
	for _, fields := range []map[string]json.RawMessage{item.Values, item.TransitionValues} {
		for id := range fields {
			if !fieldConfigIdentifier.MatchString(id) {
				return errs.Invalid("invalid_fields", "字段标识无效")
			}
		}
	}
	for id := range item.Values {
		if _, duplicate := item.TransitionValues[id]; duplicate {
			return errs.Invalid("duplicate_transition_field", "同一字段请仅在普通编辑或流转表单中提交一次")
		}
	}
	if len(item.AssigneeIDs) > 50 {
		return errs.Invalid("too_many_assignees", "单条工作项最多指派 50 人")
	}
	if !validate.ValidDefinitionIDs(item.AssigneeIDs, 50) {
		return errs.Invalid("invalid_record_batch_transition", "执行人员标识须有效且不重复")
	}
	return nil
}

// An existing link may be removed from a finished sprint. A destination
// must still accept work. Unavailable endpoints share one public error.
func CheckSprintEndpoint(record Record, typeID string, destination bool) error {
	if record.ID != "" && record.TypeID == typeID && record.ArchivedAt == nil && record.Termination == nil && record.Freeze == nil {
		category := StatusCategory(record.Workflow, record.Status)
		if !destination || category == "todo" || category == "in_progress" {
			return nil
		}
	}
	return errs.Conflict("sprint_target_unavailable", "目标迭代不可用，须为同项目中可访问的待开始或进行中迭代")
}

// SprintCapacity is the occupancy after all releases in a batch. The scope
// spans all published item relations, each of which also has its own limit.
type SprintCapacity struct {
	Active bool
	Open   int
	Links  map[string]int
}

func (capacity *SprintCapacity) Admit(relation string, limit *int) error {
	if limit != nil && capacity.Links[relation] >= *limit {
		return errs.Conflict("relation_limit", "此关系的关联数量已达到上限")
	}
	if capacity.Active && capacity.Open >= MaxSprintScopeItems {
		return errs.Conflict("sprint_too_large", "迭代关联的工作项超过 1000 条，无法记录范围")
	}
	capacity.Links[relation]++
	if capacity.Active {
		capacity.Open++
	}
	return nil
}

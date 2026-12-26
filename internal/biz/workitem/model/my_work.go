package model

import (
	"cmp"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

func (q MyWorkQuery) Normalize(actor Actor) (MyWorkQuery, error) {
	if actor.Kind() != authz.Member {
		return MyWorkQuery{}, errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	limit, err := RecordPageLimit(q.Limit)
	if err != nil {
		return MyWorkQuery{}, err
	}
	if !validate.ValidDefinitionIDs(q.ProjectIDs, 100) || !validate.ValidDefinitionIDs(q.TypeIDs, 100) {
		return MyWorkQuery{}, errs.Invalid("invalid_query", "项目和工作项类型各可选择最多 100 个有效且不重复的标识")
	}
	if !validate.ValidScheduleDate(q.DueDateFrom) || !validate.ValidScheduleDate(q.DueDateTo) ||
		(q.DueDateTo != "" && q.DueDateFrom > q.DueDateTo) {
		return MyWorkQuery{}, errs.Invalid("invalid_query", "请填写有效的截止日期范围，起始日期不能晚于结束日期")
	}
	if !validate.ValidDefinitionIDs(q.HandlingStates, 5) {
		return MyWorkQuery{}, errs.Invalid("invalid_query", "请选择有效且不重复的处理状态")
	}
	for _, state := range q.HandlingStates {
		switch state {
		case MyWorkWaitingForMe, MyWorkWaitingForOthers, MyWorkPendingExecution, MyWorkFrozen, MyWorkInProgress:
		default:
			return MyWorkQuery{}, errs.Invalid("invalid_query", "请选择有效且不重复的处理状态")
		}
	}
	// Filter order must not invalidate a cursor or mutate the caller's slices.
	q.Limit = limit
	q.ProjectIDs = slices.Sorted(slices.Values(q.ProjectIDs))
	q.TypeIDs = slices.Sorted(slices.Values(q.TypeIDs))
	q.HandlingStates = slices.Sorted(slices.Values(q.HandlingStates))
	return q, nil
}

// MemberActionGranted checks direct grants before looking up permission groups.
func MemberActionGranted(rule *configmodel.WorkItemActionRule, memberID string, editor, creator, assignee bool, roles map[string][]string) bool {
	return rule == nil || (rule.ProjectEditors && editor) || (rule.Creator && creator) ||
		(rule.Assignees && assignee) || ContainsNodeRole(rule.RoleIDs, roles, memberID)
}

func MyWorkAssignment(due string, frozen bool) MyWorkReason {
	state := MyWorkInProgress
	if frozen {
		state = MyWorkFrozen
	}
	return MyWorkReason{Kind: MyWorkReasonAssignee, HandlingState: state, DueDate: due}
}

// CompareMyWorkDates puts undated work after every dated item.
func CompareMyWorkDates(a, b string) int {
	return cmp.Compare(cmp.Or(a, "infinity"), cmp.Or(b, "infinity"))
}

// FilterReasons counts each tab before selecting it. The caller owns the slice.
func (q MyWorkQuery) FilterReasons(reasons []MyWorkReason, summary *MyWorkSummary) ([]MyWorkReason, string) {
	var due string
	matched := reasons[:0]
	seen := make(map[string]bool)
	for _, reason := range reasons {
		if reason.DueDate < q.DueDateFrom || (q.DueDateTo != "" && (reason.DueDate == "" || reason.DueDate > q.DueDateTo)) {
			continue
		}
		state := reason.HandlingState
		if summary != nil && !seen[state] {
			seen[state] = true
			switch state {
			case MyWorkWaitingForMe:
				summary.WaitingForMe++
			case MyWorkWaitingForOthers:
				summary.WaitingForOthers++
			case MyWorkPendingExecution:
				summary.PendingExecution++
			case MyWorkFrozen:
				summary.Frozen++
			case MyWorkInProgress:
				summary.InProgress++
			}
		}
		if len(q.HandlingStates) != 0 && !slices.Contains(q.HandlingStates, state) {
			continue
		}
		matched = append(matched, reason)
		if CompareMyWorkDates(reason.DueDate, due) < 0 {
			due = reason.DueDate
		}
	}
	slices.SortFunc(matched, func(a, b MyWorkReason) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), CompareMyWorkDates(a.DueDate, b.DueDate), cmp.Compare(a.NodeID, b.NodeID))
	})
	return matched, due
}

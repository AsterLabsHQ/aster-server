package model

import (
	"errors"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

// ErrWorkerNeedsExclusiveProject aborts a shared event transaction before its
// result is persisted and asks the worker to retry with the broader fence.
var ErrWorkerNeedsExclusiveProject = errors.New("automation work needs the exclusive project lock")

// WorkerSource is the work-item state relevant to automation eligibility and causation.
type WorkerSource struct {
	ID, TypeID, WorkflowID, Status, StatusCategory string
	Revision, RecoveredRevision                    int64
	ArchivedAt, TerminatedAt, FrozenAt             *time.Time
	HasNodeFlow                                    bool
}

func (source WorkerSource) TransitionSourceMatches(action AutomationAction) bool {
	return action.Kind != "transition_status" ||
		(!source.HasNodeFlow && source.WorkflowID == action.WorkflowID && source.Status == action.FromStatusID)
}

type NotificationNodeOrigin struct {
	Trigger                     AutomationTrigger
	EventID, NodeID, WorkflowID string
	Attempt                     int
}

type NotificationRecipients struct {
	Members    []string
	Resolution []AutomationNotificationRecipientResolution
}

func AuthorityUnavailable() error {
	return errs.Forbidden("automation_authority_unavailable", "自动化所需的应用安装及项目授权已失效或不可用")
}

func AssignmentForbidden() error {
	return errs.Forbidden("automation_assignment_forbidden", "请检查规则发布人的项目管理权限和应用的自动化指派授权，重新保存规则")
}

// Regranting assignment must not revive a rule approved under an earlier grant.
func AssignmentAuthorized(saved, current int64) bool {
	return saved > 0 && saved == current
}

func RequiresAssignment(actions []AutomationAction) bool {
	return slices.ContainsFunc(actions, func(action AutomationAction) bool {
		return action.Kind == AutomationSetAssignees
	})
}

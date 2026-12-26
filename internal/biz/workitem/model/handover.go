package model

import (
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

const (
	HandoverAssignee   = "assignee"
	HandoverRoles      = "roles"
	HandoverNodeOwners = "nodeOwners"
)

type MemberHandoverInput struct {
	MemberID    string   `json:"memberId"`
	SuccessorID string   `json:"successorId"`
	Kinds       []string `json:"kinds,omitempty"`
	TypeIDs     []string `json:"typeIds,omitempty"`
	PreviewHash string   `json:"previewHash,omitempty"`
}

func (in MemberHandoverInput) Normalize(actor Actor, create bool) (MemberHandoverInput, error) {
	if actor.Kind() != authz.Member {
		return MemberHandoverInput{}, errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	if !validate.ValidDefinitionIDs([]string{in.MemberID, in.SuccessorID}, 2) {
		return MemberHandoverInput{}, errs.Invalid("invalid_handover_members", "请选择不同的交接成员和接收成员")
	}
	all := []string{HandoverAssignee, HandoverRoles, HandoverNodeOwners}
	if in.Kinds == nil {
		in.Kinds = all
	}
	if len(in.Kinds) == 0 || !validate.ValidDefinitionIDs(in.Kinds, len(all)) ||
		slices.ContainsFunc(in.Kinds, func(kind string) bool { return !slices.Contains(all, kind) }) {
		return MemberHandoverInput{}, errs.Invalid("invalid_handover_kinds", "请选择有效且不重复的交接范围")
	}
	if in.TypeIDs != nil && (len(in.TypeIDs) == 0 || !validate.ValidDefinitionIDs(in.TypeIDs, 100)) {
		return MemberHandoverInput{}, errs.Invalid("invalid_handover_types", "请选择 1 至 100 个有效且不重复的工作项类型")
	}
	if create && !WorkItemRevision(in.PreviewHash).Valid() || !create && in.PreviewHash != "" {
		return MemberHandoverInput{}, errs.Invalid("invalid_handover_hash", "仅提交交接时须提供有效的预览摘要")
	}
	in.Kinds = slices.Sorted(slices.Values(in.Kinds))
	in.TypeIDs = slices.Sorted(slices.Values(in.TypeIDs))
	return in, nil
}

// Nodes come from the pinned workflow, including choices made before entry.
type HandoverNode struct {
	ID             string
	Mode           string
	State          string
	Attempt        int
	Automatic      bool
	Chosen         bool
	SourceRole     bool
	SuccessorRole  bool
	OtherOwner     bool
	IneligiblePeer bool
}

type HandoverItem struct {
	ID                 string
	Revision           int64
	Visible            bool
	Archived           bool
	Terminated         bool
	Frozen             bool
	Assigned           bool
	HasRole            bool
	InvalidRole        bool
	InactiveAssignee   bool
	InactiveRoleMember bool
	CanOwnNode         bool
	Nodes              []HandoverNode
}

type HandoverDecision struct {
	Assignee, Roles, NodeOwner, SoleActive bool
	Rejection                              *errs.Error
}

func (item HandoverItem) Decide(in MemberHandoverInput) HandoverDecision {
	d := HandoverDecision{
		Assignee: item.Assigned && slices.Contains(in.Kinds, HandoverAssignee),
		Roles:    item.HasRole && slices.Contains(in.Kinds, HandoverRoles),
	}
	for _, node := range item.Nodes {
		if node.State == NodeCompleted || node.State == NodeSkipped {
			continue
		}
		chosen := node.Chosen && slices.Contains(in.Kinds, HandoverNodeOwners)
		linked := d.Roles && node.SourceRole && (node.Mode == NodeAssigneeModeRoleLinked || node.Mode == "") && !node.Automatic
		d.NodeOwner = d.NodeOwner || chosen
		if (chosen || linked) && node.State == NodeActive && !node.OtherOwner {
			d.SoleActive = true
		}
		switch {
		case linked && !item.CanOwnNode:
			d.Rejection = errs.Invalid("handover_role_forbidden", "接收成员无法承担关联节点的必需角色")
		case chosen && (node.Automatic || node.Mode == NodeAssigneeModeRoleLinked || node.Mode == ""):
			d.Rejection = errs.Forbidden("node_assignees_edit_forbidden", "当前节点不可单独设置负责人")
		case chosen && (!item.CanOwnNode || node.IneligiblePeer):
			d.Rejection = errs.Invalid("invalid_node_assignee", "节点负责人须为分配范围内具有项目写权限的有效成员")
		case chosen && node.Mode == NodeAssigneeModeRoleScope && !node.SuccessorRole && !(d.Roles && node.SourceRole):
			d.Rejection = errs.Invalid("handover_role_required", "接收成员未担任该节点要求的角色")
		case !chosen && node.Chosen && d.Roles && node.Mode == NodeAssigneeModeRoleScope && node.SourceRole:
			d.Rejection = errs.Invalid("handover_node_required", "请同时交接受该角色限制的节点负责人")
		}
	}
	switch {
	case item.Archived:
		d.Rejection = errs.Conflict("record_archived", "已归档的工作项不能执行此操作")
	case item.Terminated || item.Frozen:
		d.Rejection, _ = errs.As(RequireRecordMutable(item.Terminated, item.Frozen))
	case d.Roles && item.InvalidRole:
		d.Rejection = errs.Invalid("invalid_record_role", "请选择工作项允许分配的流程角色")
	case d.Roles && item.InactiveRoleMember:
		d.Rejection = errs.Invalid("invalid_role_member", "流程角色须分配给当前项目成员")
	case d.Assignee && item.InactiveAssignee:
		d.Rejection = errs.Invalid("invalid_assignee", "执行人员必须是当前项目的成员")
	}
	return d
}

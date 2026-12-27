package model

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

const (
	// RecordDeleteAction and RecordRecoverAction name the recycle-bin lifecycle actions.
	RecordDeleteAction  = "delete"
	RecordRecoverAction = "recover"
)

// StaleRecordRecycleRevision returns the standard revision-conflict error for
// recycle-bin mutations.
func StaleRecordRecycleRevision() error {
	return errs.Conflict("stale_revision", "工作项已更新，请刷新后重试")
}

// NormalizeTitle trims and validates a work-item title.
func NormalizeTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if n := utf8.RuneCountInString(title); n < 1 || n > 200 || strings.ContainsRune(title, 0) {
		return "", errs.Invalid("invalid_title", "标题应为 1 至 200 个字符")
	}
	return title, nil
}

// NormalizeAssignees validates the limit and deduplicates a member assignee list.
func NormalizeAssignees(memberIDs []string) ([]string, error) {
	if len(memberIDs) > 50 {
		return nil, errs.Invalid("too_many_assignees", "单条工作项最多指派 50 人")
	}
	ids := make([]string, len(memberIDs))
	copy(ids, memberIDs)
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// Resolve against the pinned item roles, which may differ from the latest definition.
func (record Record) AutomationAssigneeCandidates(kind string, members []string, creator, roleID string, onlyIfUnassigned bool) ([]string, error) {
	if onlyIfUnassigned && len(record.AssigneeIDs) > 0 {
		return nil, errs.Conflict("automation_already_assigned", "工作项已有负责人，已跳过指派")
	}
	switch kind {
	case "members":
		return members, nil
	case "creator":
		if creator != "" {
			return []string{creator}, nil
		}
	case "role":
		for _, role := range record.RoleDefinitions {
			if role.ID == roleID && !slices.Contains(record.InactiveRoleIDs(), roleID) {
				return record.RoleAssignments[roleID], nil
			}
		}
	}
	return nil, nil
}

func (record Record) AutomationAssignees(mode string, candidates []string, eligible map[string]bool) ([]string, int, error) {
	var selected []string
	excluded := 0
	for _, id := range candidates {
		if eligible[id] {
			selected = append(selected, id)
		} else {
			excluded++
		}
	}
	if len(selected) == 0 {
		return nil, excluded, errs.Conflict("automation_no_eligible_assignees", "没有可指派的有效项目成员")
	}
	if mode == "add" {
		// Overlapping members count once toward the normal assignment limit.
		selected = append(selected, record.AssigneeIDs...)
		slices.Sort(selected)
		selected = slices.Compact(selected)
	}
	next, err := NormalizeAssignees(selected)
	if err == nil && slices.Equal(next, slices.Sorted(slices.Values(record.AssigneeIDs))) {
		return next, excluded, errs.Conflict("automation_assignees_unchanged", "负责人未变化，已跳过指派")
	}
	return next, excluded, err
}

// AccessContext carries the already-authorized access flags of a caller's
// transaction into a workitem domain transactional entrypoint.
type AccessContext struct {
	Actor         Actor
	ProjectID     string
	Admin         bool
	ProjectEditor bool
	Writing       bool
}

// CreateRecordTxRequest executes work-item creation inside the caller's tx.
type CreateRecordTxRequest struct {
	Access                   AccessContext
	ConfigRevision           int64
	Input                    CreateWorkItemInput
	InitialValues            map[string]json.RawMessage
	ImportID                 string
	TaskTemplateBaseDuration *int
	TaskTemplateNewParent    bool
	DeliverableBudget        *int
	CrossSpaceViewAttachment *CrossSpaceViewAttachment
}

// CrossSpaceViewAttachment carries resolved cross-space related-view create facts.
type CrossSpaceViewAttachment struct {
	Link             crossspacemodel.CreateCrossSpaceRecordLinkInput
	ViewID           string
	RelationRevision int64
	Filter           *crossspacemodel.CrossSpaceRelatedViewFilter
	WorkflowIDs      []string
}

// PreparedRecordCreation is an opaque handle to a validated, unpersisted
// creation returned by PrepareRecordCreationTx.
type PreparedRecordCreation struct {
	Record           Record
	IsTask           bool
	ConfigRevision   int64
	NodeFlow         *configmodel.ProjectNodeFlow
	TaskDeliverables *configmodel.ProjectPlanDeliverables
	Handle           any
}

// StagedRecordCreation is an opaque handle to a staged creation (rows inserted,
// events & deliverables pending) returned by StageRecordCreationTx.
type StagedRecordCreation struct {
	Record            Record
	IsTask            bool
	ConfigRevision    int64
	InitialLinks      []LinkEvent
	DeliverableBudget *int
	Handle            any
}

// DeliverableCauseEvidence configures causal provenance collection during
// automatic deliverable node reconciliation.
type DeliverableCauseEvidence struct {
	CollectPrerequisiteCauses bool
	InheritedRecordID         string
	InheritedCause            AutomationCause
}

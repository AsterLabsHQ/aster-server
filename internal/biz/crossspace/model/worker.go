package model

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// ErrFieldSyncNeedsExclusiveProjects is returned when a field update can affect other records.
var ErrFieldSyncNeedsExclusiveProjects = errors.New("cross-space field sync needs exclusive project locks")

type SyncJob struct {
	ID                       string
	TenantID                 string
	SourceEventID            string
	TargetEventID            string
	WorkflowRuleID           string
	RelationID               string
	Direction                string
	GrantRevision            int64
	RuleRevision             int64
	SourceDefinitionRevision int64
	TargetDefinitionRevision int64
	EdgeID                   string
	SourceProjectID          string
	SourceRecordID           string
	SourceRevision           int64
	TargetProjectID          string
	TargetRecordID           string
	TargetRevision           int64
	TargetNodeID             string
	TargetNodeAttempt        int
	FieldIDs                 []string
	NodeSync                 *NodeSyncJobData
	SharedProjects           bool
}

type SyncEnqueueCandidate struct {
	RelationID               string           `json:"relation_id"`
	Direction                string           `json:"direction"`
	GrantRevision            int64            `json:"grant_revision"`
	RuleRevision             int64            `json:"rule_revision"`
	SourceDefinitionRevision int64            `json:"source_definition_revision"`
	TargetDefinitionRevision int64            `json:"target_definition_revision"`
	EdgeID                   string           `json:"edge_id"`
	TargetProjectID          string           `json:"target_project_id"`
	TargetRecordID           string           `json:"target_record_id"`
	TargetRevision           int64            `json:"target_revision"`
	FieldIDs                 json.RawMessage  `json:"field_ids"`
	WorkflowRuleID           string           `json:"workflow_rule_id"`
	TargetNodeID             string           `json:"target_node_id"`
	TargetNodeAttempt        int              `json:"target_node_attempt"`
	NodeSync                 *NodeSyncJobData `json:"node_sync,omitempty"`
}

type NodeSyncJobData struct {
	Source NodeSyncSnapshot `json:"source"`
	Target NodeSyncSnapshot `json:"target"`
}

// Store fingerprints instead of copying node members or schedule data into jobs.
type NodeSyncSnapshot struct {
	FlowRevision   int64                        `json:"flowRevision"`
	Phase          string                       `json:"phase"`
	Attempt        int                          `json:"attempt"`
	MemberDigest   string                       `json:"memberDigest"`
	ScheduleDigest string                       `json:"scheduleDigest,omitempty"`
	PlanRevision   int64                        `json:"planRevision,omitempty"`
	RecordRevision int64                        `json:"-"`
	MemberIDs      []string                     `json:"-"`
	Schedule       *NodeSyncSchedule            `json:"-"`
	Assignment     CrossSpaceNodeSyncAssignment `json:"-"`
}

type CrossSpaceSyncRun struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind,omitempty"`
	Status     string     `json:"status"`
	Code       string     `json:"code,omitempty"`
	Attempts   int        `json:"attempts"`
	CreatedAt  time.Time  `json:"createdAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

type CrossSpaceSyncRunPage struct {
	Items      []CrossSpaceSyncRun `json:"items"`
	NextCursor string              `json:"nextCursor,omitempty"`
}

// NodeSyncSchedule is the transient schedule projection used by the worker.
type NodeSyncSchedule struct {
	StartDate       string `json:"startDate,omitempty"`
	DueDate         string `json:"dueDate,omitempty"`
	EstimateMinutes *int   `json:"estimateMinutes,omitempty"`
}

func (schedule *NodeSyncSchedule) Equal(other *NodeSyncSchedule) bool {
	if schedule == nil || other == nil {
		return schedule == other
	}
	if schedule.StartDate != other.StartDate || schedule.DueDate != other.DueDate {
		return false
	}
	if schedule.EstimateMinutes == nil || other.EstimateMinutes == nil {
		return schedule.EstimateMinutes == other.EstimateMinutes
	}
	return *schedule.EstimateMinutes == *other.EstimateMinutes
}

type ReceiptPageQuery struct {
	Limit  int
	Cursor string
}

type SyncFieldValue struct {
	Kind          string
	ValidateValue func(json.RawMessage) error
}

type SyncRecord struct {
	ID, ProjectID, WorkflowID, Status                 string
	Revision, ProjectRevision                         int64
	Fields                                            map[string]SyncFieldValue
	AdoptedSource, AdoptedTarget, AdoptedPrerequisite CrossSpaceFlowWorkflow
}

type SyncWorkflowProjection struct {
	Present, DeliverableNode           bool
	Source, Target, PrerequisiteTarget CrossSpaceFlowWorkflow
}

type WorkerNodeSnapshot struct {
	NodeSyncSnapshot
	PreviousMembersMatch func(context.Context, map[string][]string) (bool, error) `json:"-"`
}

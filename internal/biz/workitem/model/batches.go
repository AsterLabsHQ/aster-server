package model

import (
	"encoding/json"
	"time"
)

const (
	RecordBatchUpdate     = "update"
	RecordBatchTransition = "transition"
	RecordBatchArchive    = "archive"
	RecordBatchDelete     = "delete"

	RecordBatchQueued    = "queued"
	RecordBatchRunning   = "running"
	RecordBatchCompleted = "completed"
	RecordBatchFailed    = "failed"
	RecordBatchCanceled  = "canceled"
)

// RecordBatchInput changes up to 5000 work items in the background. All items
// take the same changes.
type RecordBatchInput struct {
	Action                 string              `json:"action"`
	ExpectedConfigRevision int64               `json:"expectedConfigRevision"`
	Items                  []WorkItemBatchItem `json:"items"`
	RecordBatchChanges
}

// RecordBatchChanges holds the changes of an update or a transition.
type RecordBatchChanges struct {
	Values           map[string]RecordBatchFieldChange `json:"values,omitempty"`
	AssigneeIDs      *RecordBatchAssigneeChange        `json:"assigneeIds,omitempty"`
	SprintID         RecordBatchSprint                 `json:"sprintId,omitzero"`
	Schedule         *Schedule                         `json:"schedule,omitempty"`
	Status           string                            `json:"status,omitempty"`
	TransitionValues map[string]json.RawMessage        `json:"transitionValues,omitempty"`
}

// RecordBatch is a background batch as its owner sees it.
type RecordBatch struct {
	ID            string     `json:"id"`
	Action        string     `json:"action"`
	Status        string     `json:"status"`
	TotalItems    int        `json:"totalItems"`
	ChangedItems  int        `json:"changedItems"`
	RejectedItems int        `json:"rejectedItems"`
	ErrorCode     string     `json:"errorCode,omitempty"`
	ErrorMessage  string     `json:"errorMessage,omitempty"`
	CreatedAt     time.Time  `json:"createdAt"`
	FinishedAt    *time.Time `json:"finishedAt,omitempty"`
	ExpiresAt     time.Time  `json:"expiresAt"`
	Handover      bool       `json:"handover,omitempty"`
}

type RecordBatchList struct {
	Items []RecordBatch `json:"items"`
}

// RecordBatchRejection says why a batch could not change one work item.
type RecordBatchRejection struct {
	ID      string `json:"id"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type RecordBatchRejectionList struct {
	Items []RecordBatchRejection `json:"items"`
}

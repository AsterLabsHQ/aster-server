// Package model defines transaction-bound contracts for the review bounded context.
package model

import (
	"encoding/json"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

// RecordNodeRevision is opaque and bound to one admitted node review operation.
type RecordNodeRevision = notificationmodel.RecordNodeRevision

// RevisionPurpose identifies which review operation a node revision token guards.
type RevisionPurpose string

const (
	RevisionPurposeTrim  RevisionPurpose = "review_trim"
	RevisionPurposeAdd   RevisionPurpose = "review_add"
	RevisionPurposeIssue RevisionPurpose = "review_issue"
)

// Actor carries the authenticated caller subject, optional installation bearer
// proof for read queries, and the request ID for audit attribution.
type Actor struct {
	authz.Subject
	Bearer    authz.InstallationBearer
	RequestID string
}

// IsApplication reports whether the caller is an application installation.
func (actor Actor) IsApplication() bool {
	return actor.Kind() == authz.Installation
}

type TrimRecordReviewElementInput struct {
	Revision      RecordNodeRevision `json:"revision"`
	Attempt       int                `json:"attempt"`
	DeliverableID string             `json:"deliverableId"`
}

type AddRecordReviewElementInput struct {
	Revision   RecordNodeRevision `json:"revision"`
	Attempt    int                `json:"attempt"`
	ElementKey string             `json:"elementKey"`
}

type RaiseRecordReviewIssueInput struct {
	Revision        RecordNodeRevision         `json:"revision"`
	Attempt         int                        `json:"attempt"`
	Title           string                     `json:"title"`
	Values          map[string]json.RawMessage `json:"values,omitempty"`
	AssigneeIDs     []string                   `json:"assigneeIds,omitempty"`
	ElementRecordID string                     `json:"elementRecordId,omitempty"`
}

type RaisedRecordReviewIssue struct {
	SourceNodeRevision RecordNodeRevision `json:"sourceNodeRevision,omitempty"`
	Issue              RecordReviewIssue  `json:"issue"`
}

type RecordReviewIssue struct {
	RecordID        string    `json:"recordId"`
	TypeID          string    `json:"typeId"`
	Title           string    `json:"title"`
	Status          string    `json:"status"`
	StatusName      string    `json:"statusName"`
	StatusCategory  string    `json:"statusCategory"`
	AssigneeIDs     []string  `json:"assigneeIds"`
	ElementRecordID string    `json:"elementRecordId,omitempty"`
	WorkflowID      string    `json:"workflowId"`
	Attempt         int       `json:"attempt"`
	RaisedAt        time.Time `json:"raisedAt"`
	Closed          bool      `json:"closed"`
}

type RecordReviewIssuePage struct {
	Items      []RecordReviewIssue `json:"items"`
	NextCursor string              `json:"nextCursor,omitempty"`
}

type RecordReviewIssueQuery struct {
	Limit  int
	Cursor string
}

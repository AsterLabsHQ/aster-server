package model

import eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"

type Event struct {
	eventmodel.ProjectEvent
	ChangedRoleIDs             []string            `json:"-"`
	PreviousRoleAssignments    map[string][]string `json:"-"`
	HasPreviousRoleAssignments bool                `json:"-"`
}

// EventFieldChange captures the field identity and kind needed by cross-space producers.
type EventFieldChange struct {
	Field   string
	FieldID string
}

const ReviewIssuesOpenCode = "target_review_issues_open"

type ReviewGate struct {
	Present                      bool
	RecordID, WorkflowID, NodeID string
	Attempt                      int
}

package agent

import (
	"time"
)

type StartRunInput struct {
	AgentID     string `json:"agentId"`
	Mode        string `json:"mode"`
	Instruction string `json:"instruction"`
}

type Run struct {
	ID              string     `json:"id"`
	ProjectID       string     `json:"projectId"`
	RecordID        string     `json:"recordId"`
	AgentID         string     `json:"agentId"`
	TriggeredBy     string     `json:"triggeredBy"`
	TriggerKind     string     `json:"triggerKind"`
	SourceEventID   string     `json:"sourceEventId,omitempty"`
	SourceCommentID string     `json:"sourceCommentId,omitempty"`
	CommentRevision int64      `json:"commentRevision,omitempty"`
	ConfigVersion   int64      `json:"configVersion"`
	Mode            string     `json:"mode"`
	Instruction     string     `json:"instruction,omitempty"`
	Status          string     `json:"status"`
	Reason          string     `json:"reason,omitempty"`
	Revision        int64      `json:"revision"`
	LastSeq         int64      `json:"lastSeq"`
	Attempt         int        `json:"attempt"`
	CreatedAt       time.Time  `json:"createdAt"`
	EndedAt         *time.Time `json:"endedAt,omitempty"`

	StartedAt       *time.Time       `json:"startedAt,omitempty"`
	Plan            *RunPlan         `json:"plan,omitempty"`
	PendingQuestion *PendingQuestion `json:"pendingQuestion,omitempty"`
	// Actions is nil where a run is not described for one viewer.
	Actions []string `json:"allowedActions,omitzero"`
}

type Activity struct {
	Steps       []PlanStep `json:"steps,omitempty"`
	Summary     string     `json:"summary,omitempty"`
	Question    string     `json:"question,omitempty"`
	Answer      string     `json:"answer,omitempty"`
	QuestionSeq int64      `json:"questionSeq,omitempty"`
	Seq         int64      `json:"seq"`
	Attempt     int        `json:"attempt"`
	Kind        string     `json:"kind"`
	Origin      string     `json:"origin"`
	Status      string     `json:"status,omitempty"`
	Reason      string     `json:"reason,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
}

type RunFilter struct {
	RecordID, AgentID, SourceCommentID, TriggeredBy, Status, Cursor string
	Limit                                                           int
}

type RunPage struct {
	Items      []Run  `json:"items"`
	NextCursor string `json:"nextCursor,omitempty"`
}

type ActivityPage struct {
	Items      []Activity `json:"items"`
	NextCursor int64      `json:"nextCursor,omitempty"`
}

package agent

import (
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

// RuntimeCommand binds a verified D credential to a particular registration.
// The credential epoch is determined by the server, never by the caller.
type RuntimeCommand struct {
	Subject                               authz.Subject
	KeyEpoch                              int64
	InstanceID, RequestID, IdempotencyKey string
}

type AttemptRef struct {
	ProjectID string `json:"projectId"`
	RunID     string `json:"runId"`
	Attempt   int    `json:"attempt"`
}

type RegisterInput struct {
	ProtocolVersion int      `json:"protocolVersion"`
	Profiles        []string `json:"profiles"`
	Models          []string `json:"models"`
	Tools           []string `json:"tools"`
}

type Registration struct {
	RuntimeID        string `json:"runtimeId"`
	KeyEpoch         int64  `json:"keyEpoch"`
	HeartbeatSeconds int    `json:"heartbeatSeconds"`
	LeaseSeconds     int    `json:"leaseSeconds"`
}

type HeartbeatInput struct {
	Attempts []AttemptRef `json:"attempts"`
}

type HeartbeatResult struct {
	Stop []AttemptRef `json:"stop"`
}

type ClaimInput struct {
	ClaimKey string `json:"claimKey"`
}

// ClaimResult exposes preparation data only. Starting the process requires
// a separate committed transition and a fresh run credential.
type ClaimResult struct {
	Resume *ResumeInfo `json:"resume,omitempty"`
	AttemptRef
	ConfigVersion int64     `json:"configVersion"`
	ConfigDigest  string    `json:"configDigest"`
	Profile       string    `json:"profile"`
	Skills        []Skill   `json:"skills"`
	LeaseUntil    time.Time `json:"leaseUntil"`
	DeadlineAt    time.Time `json:"deadlineAt"`
}

type StartInput struct {
	ConfigDigest string `json:"configDigest"`
}

type RotateTokenInput struct {
	ExpectedTokenEpoch int64 `json:"expectedTokenEpoch"`
}

type RenewInput struct {
	HeartbeatSeq int64 `json:"heartbeatSeq"`
}

type AttemptStatus struct {
	ResultSeq  int64  `json:"resultSeq,omitempty"`
	ResultCode string `json:"resultCode,omitempty"`
	AttemptRef
	Status     string     `json:"status"`
	Stop       bool       `json:"stop"`
	TokenEpoch int64      `json:"tokenEpoch"`
	LeaseUntil *time.Time `json:"leaseUntil,omitempty"`
	DeadlineAt *time.Time `json:"deadlineAt,omitempty"`
}

type Execution struct {
	Resume *ResumeInfo `json:"resume,omitempty"`
	AttemptStatus
	Token           string        `json:"token"`
	TokenExpiresAt  time.Time     `json:"tokenExpiresAt"`
	Config          ConfigContent `json:"config"`
	RecordID        string        `json:"recordId"`
	AgentID         string        `json:"agentId"`
	TriggeredBy     string        `json:"triggeredBy"`
	Mode            string        `json:"mode"`
	Instruction     string        `json:"instruction,omitempty"`
	SourceCommentID string        `json:"sourceCommentId,omitempty"`
	CommentRevision int64         `json:"commentRevision,omitempty"`
}

// Supports checks whether a runtime advertises all capabilities required by the agent.
func (in RegisterInput) Supports(c Agent) bool {
	if !slices.Contains(in.Profiles, c.Profile) || !slices.Contains(in.Models, c.Model) {
		return false
	}
	for _, tool := range c.MCP.Tools {
		if !slices.Contains(in.Tools, tool) {
			return false
		}
	}
	return true
}

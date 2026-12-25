package agent

import (
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

// The platform tools that a configuration can allow.
const (
	ToolReadRecord    = "record_read"
	ToolSearchRecords = "record_search"
	ToolAddComment    = "comment_add"
	ToolPatchRecord   = "record_patch"
	ToolTransition    = "record_transition"
	ToolAskHuman      = "ask_human"
)

// RunScope is what the credential of a running attempt stands for. It is a
// snapshot: a command checks all of it again in its own transaction.
type RunScope struct {
	Subject  authz.Subject
	RecordID string
	Mode     string
	Tools    []string
}

// Allows reports whether the run may use a platform tool. Only an accepted
// assignment lets an agent change the work item itself.
func (r RunScope) Allows(tool string) bool {
	if (tool == ToolPatchRecord || tool == ToolTransition) && r.Mode != "execute" {
		return false
	}
	return slices.Contains(r.Tools, tool)
}

// ToolEvidence is the activity that the platform itself writes about a change.
// Summary is shown to the triggering member. It never quotes the content.
type ToolEvidence struct {
	Tool      string   `json:"tool"`
	Summary   string   `json:"summary"`
	CommentID string   `json:"commentId,omitempty"`
	FieldIDs  []string `json:"fieldIds,omitempty"`
}

package model

import (
	"encoding/json"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

// AgentRun is the credential of a running agent. The project, the work item
// and the two members come from the run, never from the request.
type AgentRun struct {
	Subject   authz.Subject
	Token     string
	RequestID string
}

// AgentUpdateInput changes the title and ordinary fields of the work item that
// the run is about. Revision is the one that the agent itself read.
type AgentUpdateInput struct {
	Title    *string
	Values   map[string]json.RawMessage
	Revision WorkItemRevision
}

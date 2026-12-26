// Package agent holds the transaction-bound contracts of the agent context.
package agent

import (
	"context"
	"database/sql"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

// RunCommand is a change that a running agent asks for.
type RunCommand struct {
	Subject authz.Subject
	Token   string
	Tool    string
	// Lock takes the locks of the changed resources, which come before those of
	// the run in the lock order. The scope has only the coordinates of the run,
	// without its tools. A denial is reported after the run was checked.
	Lock func(tx *sql.Tx, scope agentbiz.RunScope) error
	// Apply makes the change. The credential, the lease and the access of the
	// agent and of the member it works for are valid. A nil evidence means that
	// the change was made before.
	Apply func(tx *sql.Tx, scope agentbiz.RunScope) (*agentbiz.ToolEvidence, error)
}

// RunGate admits commands of running agents. It owns the transaction, so that
// the change, the check of the lease and the evidence are committed together.
type RunGate interface {
	WithRun(ctx context.Context, command RunCommand) error
}

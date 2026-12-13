package agent

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

// Repo defines the agent management and execution operations.
type Repo interface {
	Run(ctx context.Context, viewer authz.Subject, projectID, runID string) (Run, error)
	ListRuntimes(ctx context.Context, subject authz.Subject) ([]Runtime, error)
	Runtime(ctx context.Context, subject authz.Subject, runtimeID string) (Runtime, error)
	ListAgents(ctx context.Context, subject authz.Subject) ([]AgentSummary, error)
	Agent(ctx context.Context, subject authz.Subject, agentID string) (Agent, error)
	Limits(ctx context.Context, subject authz.Subject) (Limits, error)
	IssueRuntime(ctx context.Context, cmd Command, input IssueInput) (IssuedRuntime, error)
	RotateRuntime(ctx context.Context, cmd Command, runtimeID string, expectedRevision int64) (IssuedRuntime, error)
	RevokeRuntime(ctx context.Context, cmd Command, runtimeID string, expectedRevision int64) (Result, error)
	Publish(ctx context.Context, cmd Command, agentID string, input ConfigInput) (Result, error)
	SetLimits(ctx context.Context, cmd Command, input LimitsInput) (Result, error)
	StartRun(ctx context.Context, cmd Command, projectID, recordID string, input StartRunInput) (Run, error)
	ListRuns(ctx context.Context, viewer authz.Subject, projectID string, f RunFilter) (RunPage, error)
	Activities(ctx context.Context, viewer authz.Subject, projectID, runID string, after int64, limit int) (ActivityPage, error)
}

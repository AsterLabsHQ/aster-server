package agent

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

// ToolRepo excludes management and runtime control from the work item service.
type ToolRepo interface {
	ResolveRunToken(ctx context.Context, tenantID, token string) (RunScope, error)
	Ask(ctx context.Context, subject authz.Subject, token, key, projectID, runID string, in AskInput) (ActionResult, error)
}

// Repo defines the agent management and execution operations.
type Repo interface {
	RuntimeRepo
	ToolRepo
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
	ActOnRun(ctx context.Context, cmd Command, project, runID, action string, in ActionInput) (ActionResult, error)
}

// RuntimeRepo handles runtime registration, claims, execution and reports.
type RuntimeRepo interface {
	ResolveRuntimeToken(ctx context.Context, tenantID, token string) (authz.Subject, int64, error)
	Register(ctx context.Context, cmd RuntimeCommand, in RegisterInput) (Registration, error)
	Heartbeat(ctx context.Context, cmd RuntimeCommand, in HeartbeatInput) (HeartbeatResult, error)
	Claim(ctx context.Context, cmd RuntimeCommand, in ClaimInput) (*ClaimResult, error)
	PollRetrySeconds() int
	Inspect(ctx context.Context, cmd RuntimeCommand, ref AttemptRef) (AttemptStatus, error)
	Start(ctx context.Context, cmd RuntimeCommand, ref AttemptRef, in StartInput) (Execution, error)
	RotateRunToken(ctx context.Context, cmd RuntimeCommand, ref AttemptRef, in RotateTokenInput) (Execution, error)
	Renew(ctx context.Context, cmd RuntimeCommand, ref AttemptRef, in RenewInput) (AttemptStatus, error)
	ReportActivities(ctx context.Context, cmd RuntimeCommand, ref AttemptRef, in ActivitiesInput) (ActionResult, error)
	ReportUsage(ctx context.Context, cmd RuntimeCommand, ref AttemptRef, in UsageInput) (ActionResult, error)
	Finish(ctx context.Context, cmd RuntimeCommand, ref AttemptRef, in FinishInput) (ActionResult, error)
	Stopped(ctx context.Context, cmd RuntimeCommand, ref AttemptRef, in StoppedInput) (ActionResult, error)
}

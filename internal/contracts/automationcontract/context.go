package automationcontract

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/kernel/authz"
)

// Actor carries the identity and credential coordinates already supplied by a composition root.
type Actor struct {
	TenantID       string
	MemberID       string
	RequestID      string
	AppID          string
	InstallationID string
	TokenDigest    [32]byte `json:"-"`
}

func (a Actor) IsApplication() bool {
	return a.AppID != "" || a.InstallationID != "" || a.TokenDigest != [32]byte{}
}

func (a Actor) AuthorizationSubject() (authz.Subject, error) {
	if !a.IsApplication() {
		return authz.NewMemberSubject(a.TenantID, a.MemberID)
	}
	if a.MemberID != "" {
		return authz.Subject{}, authz.ErrInvalidSubject
	}
	return authz.NewInstallationSubject(a.TenantID, a.AppID, a.InstallationID)
}

// Cause identifies the initiating rule run for audit attribution.
type Cause struct {
	ProjectID string
	RunID     string
}

type causeKey struct{}

type causeScope struct {
	tx       *sql.Tx
	tenantID string
	cause    Cause
}

// WithCause records provenance for one transaction and conveys no authority.
func WithCause(ctx context.Context, tx *sql.Tx, tenantID string, cause Cause) context.Context {
	return context.WithValue(ctx, causeKey{}, causeScope{tx: tx, tenantID: tenantID, cause: cause})
}

func CauseFrom(ctx context.Context, tx *sql.Tx, tenantID string) Cause {
	scope, ok := ctx.Value(causeKey{}).(causeScope)
	if !ok || tx == nil || scope.tx != tx || tenantID == "" || scope.tenantID != tenantID {
		return Cause{}
	}
	return scope.cause
}

func MergeCause(a, b Cause) Cause {
	if b.RunID == "" {
		return a
	}
	if a.RunID == "" || b.ProjectID < a.ProjectID || (b.ProjectID == a.ProjectID && b.RunID < a.RunID) {
		return b
	}
	return a
}

// InstallationExecution holds an installation's rule authority for one transaction.
// The issuer still verifies live grants and the authorized run receipt.
type InstallationExecution struct {
	Tx                 *sql.Tx
	Subject            authz.Subject
	ProjectID          string
	ProjectRevision    int64
	AuthorizationID    int64
	InstallationLocked bool
	SharedProject      bool
	RuleID             string
	RuleRevision       int64
	SourceTypeID       string
	ActionJSON         []byte
	UsedRuns           map[string]bool
}

type installationExecutionKey struct{}

func WithInstallationExecution(ctx context.Context, execution *InstallationExecution) context.Context {
	return context.WithValue(ctx, installationExecutionKey{}, execution)
}

func InstallationExecutionForActor(ctx context.Context, actor Actor) *InstallationExecution {
	execution, _ := ctx.Value(installationExecutionKey{}).(*InstallationExecution)
	if execution == nil || actor.TokenDigest != [32]byte{} {
		return nil
	}
	subject, err := actor.AuthorizationSubject()
	if err != nil || subject != execution.Subject {
		return nil
	}
	return execution
}

func (execution *InstallationExecution) MatchesProject(tx *sql.Tx, actor Actor, projectID string) bool {
	if execution == nil || tx == nil || execution.Tx != tx || execution.ProjectID != projectID ||
		execution.AuthorizationID < 1 || actor.TokenDigest != [32]byte{} {
		return false
	}
	subject, err := actor.AuthorizationSubject()
	return err == nil && subject.InstallationID() != "" && subject == execution.Subject
}

// ActionExecution binds one authorized rule action to its source revision and run.
type ActionExecution struct {
	Execution      *InstallationExecution
	SourceID       string
	SourceRevision int64
	RunID          string
	DryRun         bool
	Action         AutomationAction
}

type actionExecutionKey struct{}

func WithActionExecution(ctx context.Context, command *ActionExecution) context.Context {
	return context.WithValue(ctx, actionExecutionKey{}, command)
}

func ActionExecutionForActor(ctx context.Context, actor Actor) *ActionExecution {
	command, _ := ctx.Value(actionExecutionKey{}).(*ActionExecution)
	if command == nil || command.Execution == nil || command.Execution != InstallationExecutionForActor(ctx, actor) {
		return nil
	}
	return command
}

func (command *ActionExecution) MatchesProject(tx *sql.Tx, actor Actor, projectID string) bool {
	return command != nil && command.Execution.MatchesProject(tx, actor, projectID) &&
		(command.DryRun || (command.Execution.InstallationLocked && command.RunID != ""))
}

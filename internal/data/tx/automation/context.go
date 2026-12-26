package automation

import (
	"context"
	"database/sql"
	"reflect"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
)

type causeKey struct{}

type causeScope struct {
	tx       *sql.Tx
	tenantID string
	cause    automationmodel.Cause
}

// WithCause records provenance for one transaction and conveys no authority.
func WithCause(ctx context.Context, tx *sql.Tx, tenantID string, cause automationmodel.Cause) context.Context {
	return context.WithValue(ctx, causeKey{}, causeScope{tx: tx, tenantID: tenantID, cause: cause})
}

func CauseFrom(ctx context.Context, tx *sql.Tx, tenantID string) automationmodel.Cause {
	scope, ok := ctx.Value(causeKey{}).(causeScope)
	if !ok || tx == nil || scope.tx != tx || tenantID == "" || scope.tenantID != tenantID {
		return automationmodel.Cause{}
	}
	return scope.cause
}

// InstallationExecution holds an installation's rule authority for one transaction.
// The issuer still verifies live grants and the authorized run receipt.
type InstallationExecution struct {
	Tx                   *sql.Tx
	Subject              authz.Subject
	ProjectID            string
	ProjectRevision      int64
	AuthorizationID      int64
	AssignmentGeneration int64
	PublisherID          string
	InstallationLocked   bool
	SharedProject        bool
	RuleID               string
	RuleRevision         int64
	SourceTypeID         string
	ActionJSON           []byte
	ActionsJSON          []byte
	UsedRuns             map[string]bool
	UsedSteps            map[string]map[int]bool
}

type installationExecutionKey struct{}

func WithInstallationExecution(ctx context.Context, execution *InstallationExecution) context.Context {
	return context.WithValue(ctx, installationExecutionKey{}, execution)
}

func InstallationExecutionForActor(ctx context.Context, actor automationmodel.Actor) *InstallationExecution {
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

func (execution *InstallationExecution) MatchesProject(tx *sql.Tx, actor automationmodel.Actor, projectID string) bool {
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
	StepIndex      int
	DryRun         bool
	Action         automationmodel.AutomationAction
	assignment     *ActionExecution
}

// MatchesAssignment rejects retargeting a prepared step, including edits to nested selectors.
func (command *ActionExecution) MatchesAssignment() bool {
	if command == nil || command.assignment == nil || command.Execution == nil {
		return false
	}
	pinned := command.assignment
	return command.Execution.Tx == pinned.Execution.Tx && reflect.DeepEqual(command.Execution, pinned.Execution) &&
		command.SourceID == pinned.SourceID &&
		command.SourceRevision == pinned.SourceRevision && command.StepIndex == pinned.StepIndex &&
		command.DryRun == pinned.DryRun && command.RunID == pinned.RunID &&
		(command.DryRun || command.Execution.UsedSteps[command.RunID][command.StepIndex]) &&
		reflect.DeepEqual(command.Action, pinned.Action)
}

type actionExecutionKey struct{}

func WithActionExecution(ctx context.Context, command *ActionExecution) context.Context {
	return context.WithValue(ctx, actionExecutionKey{}, command)
}

func ActionExecutionForActor(ctx context.Context, actor automationmodel.Actor) *ActionExecution {
	command, _ := ctx.Value(actionExecutionKey{}).(*ActionExecution)
	if command == nil || command.Execution == nil || command.Execution != InstallationExecutionForActor(ctx, actor) {
		return nil
	}
	return command
}

func (command *ActionExecution) MatchesProject(tx *sql.Tx, actor automationmodel.Actor, projectID string) bool {
	return command != nil && command.Execution.MatchesProject(tx, actor, projectID) &&
		(command.DryRun || (command.Execution.InstallationLocked && command.RunID != ""))
}

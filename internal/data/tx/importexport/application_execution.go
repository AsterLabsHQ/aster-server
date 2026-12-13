package importexport

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

// ApplicationExecution scopes a queued application import session to the
// verified installation proof and project lock set of the active transaction.
type ApplicationExecution interface {
	SessionID() string
	RequireInstallation(tx *sql.Tx, subject authz.Subject, tokenDigest [32]byte, scope string, lock bool) error
	RequireProject(tx *sql.Tx, subject authz.Subject, tokenDigest [32]byte, projectID string, write bool) error
}

type applicationExecutionKey struct{}

// WithApplicationExecution attaches a transaction-bound queued import
// installation execution proof to ctx.
func WithApplicationExecution(ctx context.Context, exec ApplicationExecution) context.Context {
	if exec == nil {
		return ctx
	}
	return context.WithValue(ctx, applicationExecutionKey{}, exec)
}

// ApplicationExecutionFrom returns the queued import installation execution
// attached to ctx, or nil when absent.
func ApplicationExecutionFrom(ctx context.Context) ApplicationExecution {
	exec, _ := ctx.Value(applicationExecutionKey{}).(ApplicationExecution)
	return exec
}

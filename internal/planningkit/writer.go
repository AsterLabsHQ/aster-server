package planningkit

import (
	"context"
	"database/sql"
)

// DateRuleBindingsWriter executes transaction-bound peer-project locking and
// persistence for project_cross_project_date_rule_bindings owned by the
// planning domain inside the caller's *sql.Tx.
type DateRuleBindingsWriter interface {
	LockPeerProjects(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, bindings []CrossProjectDateRuleBinding) error
	PersistBindings(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, revision int64, bindings []CrossProjectDateRuleBinding) error
}

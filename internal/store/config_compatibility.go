package store

import (
	"context"
	"database/sql"
)

type configScope struct {
	tx      *sql.Tx
	tenant  string
	project string
}

func (scope configScope) requireNoMatch(ctx context.Context, code, message, statement string, args ...any) error {
	var exists bool
	if err := scope.tx.QueryRowContext(ctx, statement, scope.args(args...)...).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return conflict(code, message)
	}
	return nil
}

func (scope configScope) args(args ...any) []any {
	return append([]any{scope.tenant, scope.project}, args...)
}

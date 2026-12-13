package db

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// Standard PostgreSQL SQLSTATE codes inspected by platform and domain packages.
const (
	SQLStateForeignKeyViolation  = "23503"
	SQLStateUniqueViolation      = "23505"
	SQLStateCheckViolation       = "23514"
	SQLStateSerializationFailure = "40001"
	SQLStateDeadlockDetected     = "40P01"
)

// SQLState extracts the 5-character PostgreSQL SQLSTATE code from err if present.
func SQLState(err error) (string, bool) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr != nil && pgErr.Code != "" {
		return pgErr.Code, true
	}
	return "", false
}

// IsUniqueViolation reports whether err is a PostgreSQL unique constraint violation (23505).
func IsUniqueViolation(err error) bool {
	code, ok := SQLState(err)
	return ok && code == SQLStateUniqueViolation
}

// IsForeignKeyViolation reports whether err is a PostgreSQL foreign key violation (23503).
func IsForeignKeyViolation(err error) bool {
	code, ok := SQLState(err)
	return ok && code == SQLStateForeignKeyViolation
}

// IsCheckViolation reports whether err is a PostgreSQL check constraint violation (23514).
func IsCheckViolation(err error) bool {
	code, ok := SQLState(err)
	return ok && code == SQLStateCheckViolation
}

// IsRetryableTxError reports whether err is a transient PostgreSQL transaction
// conflict (serialization failure 40001 or deadlock detected 40P01) that is
// safe to retry at the transaction boundary.
func IsRetryableTxError(err error) bool {
	code, ok := SQLState(err)
	return ok && (code == SQLStateSerializationFailure || code == SQLStateDeadlockDetected)
}

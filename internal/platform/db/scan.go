package db

import (
	"database/sql"
	"errors"
)

// RowScanner matches the Scan method of *sql.Row and *sql.Rows.
type RowScanner interface {
	Scan(dest ...any) error
}

// IsNoRows reports whether err wraps sql.ErrNoRows.
func IsNoRows(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}

// ScanRows drains an already-obtained *sql.Rows, always closing it, and returns
// a non-nil slice of scanned values.
func ScanRows[T any](rows *sql.Rows, scan func(RowScanner) (T, error)) ([]T, error) {
	defer rows.Close()
	result := make([]T, 0)
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// ScanOne scans an already-obtained *sql.Row using scan.
func ScanOne[T any](row *sql.Row, scan func(RowScanner) (T, error)) (T, error) {
	return scan(row)
}

// ScanOptional scans an already-obtained *sql.Row, translating sql.ErrNoRows
// into (zero, false, nil).
func ScanOptional[T any](row *sql.Row, scan func(RowScanner) (T, error)) (T, bool, error) {
	item, err := scan(row)
	if errors.Is(err, sql.ErrNoRows) {
		var zero T
		return zero, false, nil
	}
	if err != nil {
		var zero T
		return zero, false, err
	}
	return item, true, nil
}

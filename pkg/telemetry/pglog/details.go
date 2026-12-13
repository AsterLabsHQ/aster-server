// Package pglog provides PostgreSQL diagnostics for backend failure logs.
package pglog

import (
	"log/slog"

	"github.com/jackc/pgx/v5/pgconn"
)

// Details applies one step of errors.As. The caller owns the bounded tree walk.
func Details(err error) []slog.Attr {
	pg, ok := err.(*pgconn.PgError)
	if !ok {
		as, ok := err.(interface{ As(any) bool })
		if !ok || !as.As(&pg) {
			return nil
		}
	}
	if pg == nil {
		return nil
	}
	attrs := make([]slog.Attr, 0, 7)
	for _, field := range []slog.Attr{
		slog.String("sqlstate", pg.Code),
		slog.String("pg_severity", pg.SeverityUnlocalized),
		slog.String("pg_schema", pg.SchemaName),
		slog.String("pg_table", pg.TableName),
		slog.String("pg_column", pg.ColumnName),
		slog.String("pg_constraint", pg.ConstraintName),
		slog.String("pg_routine", pg.Routine),
	} {
		if field.Value.String() != "" {
			attrs = append(attrs, field)
		}
	}
	return attrs
}

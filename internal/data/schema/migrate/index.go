package migrate

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Only simple, unqualified column lists are supported. Reconstructing the
// statement lets us pin both commands to the ledger's schema, including DROP
// when another schema on search_path contains an index with the same name.
const indexIdentifier = `[a-z_][a-z0-9_]{0,62}`

var (
	createIndex = regexp.MustCompile(`^create (unique )?index (concurrently )?(` + indexIdentifier +
		`) on (` + indexIdentifier + `)(?: using btree)? ?\( ?(` + indexIdentifier + `(?: ?, ?` + indexIdentifier + `)*) ?\)$`)
	dropIndex = regexp.MustCompile(`^drop index concurrently (` + indexIdentifier + `)$`)
)

type indexOperation struct {
	name, table  string
	columns      []string
	unique, drop bool
}

func parseIndex(body, definition string) (*indexOperation, error) {
	normalize := func(s string) string {
		s = strings.TrimSuffix(strings.TrimSpace(s), ";")
		return strings.ToLower(strings.Join(strings.Fields(s), " "))
	}
	statement := normalize(body)
	drop := dropIndex.FindStringSubmatch(statement)
	if drop != nil {
		// Pin the old definition in the migration checksum. Name alone
		// cannot establish which index the operator intended to remove.
		statement = normalize(definition)
	} else if definition != "" {
		return nil, fmt.Errorf("index-definition is only supported for DROP INDEX CONCURRENTLY")
	}
	fields := createIndex.FindStringSubmatch(statement)
	if drop != nil {
		if fields == nil || fields[2] != "" || fields[3] != drop[1] {
			return nil, fmt.Errorf("DROP INDEX CONCURRENTLY requires a matching index-definition (CREATE INDEX without CONCURRENTLY)")
		}
	} else if fields == nil || fields[2] == "" {
		return nil, fmt.Errorf("expected a single concurrent btree index operation")
	}
	columns := strings.Split(strings.ReplaceAll(fields[5], " ", ""), ",")
	if len(columns) > 32 {
		return nil, fmt.Errorf("too many index columns")
	}
	return &indexOperation{name: fields[3], table: fields[4], columns: columns, unique: fields[1] != "", drop: drop != nil}, nil
}

type indexState struct {
	schema         string
	oid            uint32
	present, ready bool
}

func (op *indexOperation) inspect(ctx context.Context, conn *sql.Conn, target uint32) (indexState, error) {
	// Start from pg_class so a non-index collision cannot appear absent.
	// Check the recorded DROP OID in the same snapshot, even if the index
	// has moved to another schema or no longer has its original name.
	// Compare the complete PG 17 deparse, including the schema, uniqueness
	// and key order. Reject attached indexes even if their text matches.
	var state indexState
	var targetExists, matches bool
	err := conn.QueryRowContext(ctx, `
		SELECT n.nspname, coalesce(c.oid::bigint, 0), c.oid IS NOT NULL,
		       coalesce(i.indisvalid AND i.indisready AND i.indislive, false),
		       EXISTS (SELECT FROM pg_catalog.pg_class WHERE oid = $5::oid),
		       coalesce(c.relkind = 'i' AND c.relowner = t.relowner AND i.indrelid = t.oid
		         AND NOT i.indisreplident
		         AND NOT EXISTS (SELECT FROM pg_catalog.pg_constraint WHERE conindid = c.oid)
		         AND NOT EXISTS (SELECT FROM pg_catalog.pg_inherits WHERE inhrelid = c.oid)
		         AND pg_catalog.pg_get_indexdef(i.indexrelid) = pg_catalog.format(
		           'CREATE %sINDEX %I ON %I.%I USING %I (%s)',
		           CASE WHEN $3::boolean THEN 'UNIQUE ' ELSE '' END,
		           coalesce(c.relname, $1::name), n.nspname, t.relname, 'btree',
		           (SELECT pg_catalog.string_agg(pg_catalog.quote_ident(col), ', ' ORDER BY pos)
		            FROM pg_catalog.unnest(pg_catalog.string_to_array($4, ',')) WITH ORDINALITY AS k(col, pos))
		         ), false)
		FROM pg_catalog.pg_namespace n
		JOIN pg_catalog.pg_class t ON t.relnamespace = n.oid AND t.relname = $2
		LEFT JOIN pg_catalog.pg_class c ON c.relnamespace = n.oid AND c.relname = $1
		LEFT JOIN pg_catalog.pg_index i ON i.indexrelid = c.oid
		WHERE n.nspname = current_schema AND t.relkind = 'r'
		  AND pg_catalog.pg_get_userbyid(t.relowner) = current_user`,
		op.name, op.table, op.unique, strings.Join(op.columns, ","), target).
		Scan(&state.schema, &state.oid, &state.present, &state.ready, &targetExists, &matches)
	if err != nil {
		return state, fmt.Errorf("inspect index %s on migration-owned table %s: %w", op.name, op.table, err)
	}
	if op.drop && targetExists && state.oid != target {
		return state, fmt.Errorf("DROP target %s OID %d still exists under a different name or schema", op.name, target)
	}
	if state.present && !matches {
		return state, fmt.Errorf("index %s ownership or definition mismatch, verify its origin before recovery", op.name)
	}
	return state, nil
}

func (op *indexOperation) preflight(ctx context.Context, conn *sql.Conn) (uint32, error) {
	state, err := op.inspect(ctx, conn, 0)
	if err != nil {
		return 0, err
	}
	if op.drop && !state.present {
		return 0, fmt.Errorf("DROP target %s does not exist", op.name)
	}
	if !op.drop && state.present {
		return 0, fmt.Errorf("index %s predates this migration", op.name)
	}
	return state.oid, nil
}

func (op *indexOperation) finish(ctx context.Context, conn *sql.Conn, target, confirmed uint32) error {
	state, err := op.inspect(ctx, conn, target)
	if err != nil {
		return err
	}
	if op.drop && state.present && state.oid != target {
		return fmt.Errorf("DROP target %s changed OID from %d to %d", op.name, target, state.oid)
	}
	if !op.drop && state.oid != confirmed {
		return fmt.Errorf("CREATE target %s has OID %d, verify its origin before recovery with --confirm-index-oid", op.name, state.oid)
	}
	if op.drop && !state.present || !op.drop && state.ready {
		return nil
	}
	// A failed concurrent build can leave a matching INVALID index.
	// Only explicit recovery may clean one up. The applying row survives
	// both commands, including any failure between them.
	if state.present {
		if err := execIndex(ctx, conn, op, state.schema, true); err != nil {
			return err
		}
	}
	if !op.drop {
		if err := execIndex(ctx, conn, op, state.schema, false); err != nil {
			return err
		}
	}
	state, err = op.inspect(ctx, conn, target)
	if err != nil {
		return err
	}
	if op.drop && state.present || !op.drop && !state.ready {
		return fmt.Errorf("index operation incomplete for %s", op.name)
	}
	return nil
}

func execIndex(ctx context.Context, conn *sql.Conn, op *indexOperation, schema string, drop bool) error {
	_, err := conn.ExecContext(ctx, op.statement(schema, drop))
	return err
}

func (op *indexOperation) statement(schema string, drop bool) string {
	if drop {
		return "DROP INDEX CONCURRENTLY " + pgx.Identifier{schema, op.name}.Sanitize()
	}
	var unique string
	if op.unique {
		unique = "UNIQUE "
	}
	keys := make([]string, len(op.columns))
	for i, col := range op.columns {
		keys[i] = pgx.Identifier{col}.Sanitize()
	}
	return "CREATE " + unique + "INDEX CONCURRENTLY " + pgx.Identifier{op.name}.Sanitize() +
		" ON " + pgx.Identifier{schema, op.table}.Sanitize() + " USING btree (" + strings.Join(keys, ", ") + ")"
}

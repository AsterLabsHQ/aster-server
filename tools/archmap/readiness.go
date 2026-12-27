package archmap

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const readinessSQL = ActiveSchemaPath + "/runtime_status.sql"

// The migration executor embeds this file as a single opaque string.
// Inspect each view separately, including writes inside its CTEs.
func checkReadiness(root string, routines map[string]bool) error {
	raw, err := os.ReadFile(filepath.Join(root, readinessSQL))
	if err != nil {
		return err
	}
	tokens, err := tokenizeSQL(string(raw), 1)
	if err != nil {
		return fmt.Errorf("%s: %w", readinessSQL, err)
	}
	// Each view has its own complete set of inputs. In particular, only the
	// status view can read installed checksums, and it must check the login.
	inputs := map[string][]string{
		"runtime_grant_projection": {
			"pg_attribute", "pg_class", "pg_constraint", "pg_index", "pg_proc", "pg_roles",
			"runtime_service_grants", "runtime_table_write_policy", "schema_migrations",
		},
		"runtime_object_privileges": {"pg_attribute", "runtime_grant_projection"},
		"runtime_schema_status": {
			"pg_auth_members", "pg_class", "pg_database", "pg_namespace", "pg_roles",
			"runtime_grant_checksums", "runtime_object_privileges", "runtime_service_grants",
			"runtime_table_write_policy", "schema_migrations",
		},
	}
	seen := make(map[string]bool)
	for start := 0; start < len(tokens); {
		end := sqlStatementEnd(tokens, start)
		stmt := tokens[start:end]
		start = end + 1
		if len(stmt) == 0 {
			continue
		}
		source := sqlFileAt(readinessSQL, stmt[0].line)
		i := 1
		if sqlIs(stmt, i, "or", "replace") {
			i += 2
		}
		if !sqlIs(stmt, 0, "create") || !sqlIs(stmt, i, "view") {
			return fmt.Errorf("%s: only readiness view definitions are allowed", source)
		}
		name, i := sqlNameAt(stmt, i+1)
		required, ok := inputs[name]
		if !ok {
			return fmt.Errorf("%s: unexpected readiness view %q", source, name)
		}
		if seen[name] {
			return fmt.Errorf("%s: duplicate readiness view %s", source, name)
		}
		seen[name] = true
		if name == "runtime_schema_status" {
			// Runtime logins query this view without direct access to the
			// ledger or installed checksums.
			if !sqlIs(stmt, i, "with", "(", "security_barrier", "=", "true", ",", "security_invoker", "=", "false", ")") {
				return fmt.Errorf("%s: runtime_schema_status requires a security barrier and owner privileges", source)
			}
			i = sqlGroupEnd(stmt, i+1) + 1
		}
		if !sqlIs(stmt, i, "as") {
			return fmt.Errorf("%s: expected AS query for %s", source, name)
		}
		query := stmt[i+1:]
		var effects RuntimeSQL
		if !sqlIs(query, runtimeSQLCommand(query), "select") || topLevelSQLKeyword(query, "into") ||
			effects.inspectPrivileges(query) != nil || len(effects.Locks) != 0 ||
			len(sqlWrites(query)) != 0 || len(sqlRoutineCalls(query, routines)) != 0 {
			return fmt.Errorf("%s: %s must be a read-only query without application or sequence calls", source, name)
		}
		reads, dynamic := readSources(query, nil)
		if dynamic {
			return fmt.Errorf("%s: unresolved readiness relation in %s", source, name)
		}
		for i, table := range reads {
			if strings.HasPrefix(table, "pg_catalog.pg_") {
				table = strings.TrimPrefix(table, "pg_catalog.")
				reads[i] = table
			}
			if !slices.Contains(required, table) {
				return fmt.Errorf("%s: readiness view %s cannot read %s", source, name, table)
			}
			if _, view := inputs[table]; view && !seen[table] {
				return fmt.Errorf("%s: missing prerequisite readiness view %s", source, table)
			}
		}
		for _, table := range required {
			if !slices.Contains(reads, table) {
				return fmt.Errorf("%s: readiness view %s must read %s", source, name, table)
			}
		}
		if name == "runtime_schema_status" && !slices.ContainsFunc(query, func(token sqlToken) bool { return token.is("current_user") }) {
			return fmt.Errorf("%s: runtime_schema_status must check the current user", source)
		}
	}
	for _, name := range sortedSQLNames(inputs) {
		if !seen[name] {
			return fmt.Errorf("%s: missing %s view", readinessSQL, name)
		}
	}
	return nil
}

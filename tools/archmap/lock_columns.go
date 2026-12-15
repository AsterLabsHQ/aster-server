package archmap

import (
	"fmt"
	"regexp"
	"slices"
)

var sensitiveLockName = regexp.MustCompile("(?i)tenant|password|passwd|secret|credential|digest|hash|token|salt|key|session|nonce|signature")
var lockTableName = regexp.MustCompile("^[a-z][a-z0-9_]*$")

// Validate the configured column against the baseline, including constraints
// added by ALTER TABLE and unique indexes outside CREATE TABLE.
func (inventory SQLInventory) validateLockColumn(table, column string) error {
	invalid := fmt.Errorf("unsafe or missing db_lock_columns entry for %s.%s", table, column)
	if !lockTableName.MatchString(table) || sensitiveLockName.MatchString(column) ||
		!slices.ContainsFunc(inventory.Tables, func(t SQLTable) bool { return t.Name == table }) {
		return invalid
	}
	if _, protected := inventory.writePolicy[table]; protected {
		return invalid
	}
	switch column {
	case "id", "user_id", "member_id", "tenant_id", "role", "digest", "authorization_id", "expires_at", "revoked_at":
		return invalid
	case "runtime_lock", "authenticated_at", "granted_at", "last_seen_at", "created_at", "updated_at":
	default:
		return invalid
	}
	found := false
	for _, def := range inventory.lockTables[table] {
		tokens := def.tokens
		uniqueIndex := sqlIs(tokens, 0, "create", "unique", "index")
		for i := def.start; i < len(tokens); i++ {
			if !tokens[i].name() || tokens[i].value != column {
				continue
			}
			if column == "runtime_lock" || uniqueIndex {
				return invalid
			}
			if sqlIs(tokens, i+1, "timestamp") || sqlIs(tokens, i+1, "timestamptz") {
				found = true
			}
		}
		if lockColumnIsKey(def, column) {
			return invalid
		}
	}
	// runtime_lock is reserved for the null-only column installed by migrate.
	if column != "runtime_lock" && !found {
		return invalid
	}
	return nil
}

func lockColumnIsKey(def sqlDefinition, column string) bool {
	tokens := def.tokens
	start := def.start
	if sqlIs(tokens, start, "(") {
		start++
	}
	for i := start; i < len(tokens); i++ {
		switch {
		case i == start && sqlIs(tokens, i, "add"):
			start++
			if sqlIs(tokens, start, "column") {
				start++
			}
			if sqlIs(tokens, start, "if", "not", "exists") {
				start += 3
			}
		case sqlIs(tokens, i, ","):
			start = i + 1
		case sqlIs(tokens, i, "("):
			i = sqlGroupEnd(tokens, i)
		case sqlIs(tokens, i, "primary", "key"), sqlIs(tokens, i, "foreign", "key"),
			sqlIs(tokens, i, "unique"), sqlIs(tokens, i, "references"):
			if start < len(tokens) && tokens[start].value == column {
				return true
			}
			for j := i + 1; j < len(tokens) && !sqlIs(tokens, j, ","); j++ {
				if sqlIs(tokens, j, "(") {
					columns, _ := sqlColumnList(tokens, j)
					if slices.Contains(columns, column) {
						return true
					}
					break
				}
			}
		}
	}
	return false
}

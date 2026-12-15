package archmap

import (
	"fmt"
	"regexp"
	"slices"
)

var lockTableName = regexp.MustCompile("^[a-z][a-z0-9_]*$")

// Only accept the exact, top-level column declaration in the baseline.
// No other constraint, ALTER TABLE or index may use the column.
func (inventory SQLInventory) validateLockColumn(table, column string) error {
	invalid := fmt.Errorf("unsafe or missing db_lock_columns entry for %s.%s", table, column)
	if !lockTableName.MatchString(table) || column != "runtime_lock" ||
		!slices.ContainsFunc(inventory.Tables, func(t SQLTable) bool { return t.Name == table }) {
		return invalid
	}
	if _, protected := inventory.writePolicy[table]; protected {
		return invalid
	}
	want := []string{column, "boolean", "check", "(", column, "is", "null", ")"}
	found := false
	for _, def := range inventory.lockTables[table] {
		tokens := def.tokens
		depth := 0
		for i := def.start; i < len(tokens); i++ {
			switch {
			case tokens[i].is("("):
				depth++
			case tokens[i].is(")"):
				depth--
			case tokens[i].name() && tokens[i].value == table+"_"+column+"_check":
				return invalid
			case tokens[i].name() && tokens[i].value == column:
				end := i + len(want)
				if found || def.file != ActiveBaselineSQL || !sqlIs(tokens, 0, "create", "table", table, "(") ||
					depth != 1 || !(i == def.start+1 || sqlIs(tokens, i-1, ",")) ||
					!sqlIs(tokens, i, want...) || !(sqlIs(tokens, end, ",") || sqlIs(tokens, end, ")")) {
					return invalid
				}
				found = true
				i = end - 1
			}
		}
	}
	if !found {
		return invalid
	}
	return nil
}

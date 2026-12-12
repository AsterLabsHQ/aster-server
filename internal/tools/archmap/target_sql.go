package archmap

import "fmt"

// CheckProjectionSQL adds the target query/access restrictions to the runtime
// effect scan. Only access/lock may request a row lock. Start with a small
// set of reviewed builtins; arbitrary stored functions can mutate state.
func CheckProjectionSQL(source string, allowRowLocks bool) error {
	tokens, err := tokenizeSQL(source, 1)
	if err != nil {
		return err
	}
	if len(tokens) == 0 {
		return fmt.Errorf("empty projection SQL")
	}
	for start := 0; start < len(tokens); {
		end := sqlStatementEnd(tokens, start)
		statement := tokens[start:end]
		start = end + 1
		command := runtimeSQLCommand(statement)
		if !sqlIs(statement, command, "select") && !sqlIs(statement, command, "values") {
			return fmt.Errorf("projection requires a read statement")
		}
		writes, err := inspectRuntimeStatement(statement)
		if err != nil {
			return err
		}
		if len(writes) != 0 {
			return fmt.Errorf("projection contains a write")
		}
	}
	for i, tok := range tokens {
		if !allowRowLocks && rowLockAt(tokens, i) {
			return fmt.Errorf("row lock outside access/lock")
		}
		if !tok.name() || sqlIs(tokens, i-1, ".") {
			continue
		}
		name, next := sqlNameAt(tokens, i)
		if !sqlIs(tokens, next, "(") {
			continue
		}
		if tok.is("select") || tok.is("where") || tok.is("as") || tok.is("from") ||
			tok.is("in") || tok.is("exists") || tok.is("and") || tok.is("or") || tok.is("values") {
			continue
		}
		switch name {
		case "count", "sum", "min", "max", "avg", "coalesce", "nullif", "lower", "upper":
		default:
			return fmt.Errorf("unapproved projection function %s", name)
		}
	}
	return nil
}

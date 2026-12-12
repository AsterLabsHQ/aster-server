package archmap

// IsSQLFragment recognizes statement and predicate shapes in Go strings.
// Lexing first keeps quoted words and comments opaque. A lone verb such as
// "select" in a label or a message is not evidence of a SQL statement.
func IsSQLFragment(source string) bool {
	tokens, err := tokenizeSQL(source, 1)
	if err != nil || len(tokens) < 2 {
		return false
	}
	for i, t := range tokens {
		switch {
		case t.is("select") && i+1 < len(tokens):
			// A scalar SELECT needs no FROM. Also match nested selects, as
			// used by the historical review and planning expressions.
			next := tokens[i+1]
			if !next.name() || (i == 0 && len(tokens) == 2) || (i+2 < len(tokens) && tokens[i+2].kind == sqlSymbol) ||
				sqlIs(tokens, i+2, "as") || next.is("current_date") || next.is("current_time") ||
				next.is("current_timestamp") || next.is("current_user") || next.is("null") ||
				next.is("true") || next.is("false") || next.is("case") || next.is("distinct") {
				return true
			}
			for j := i + 2; j < len(tokens); j++ {
				if sqlIs(tokens, j, "from") || sqlIs(tokens, j, "where") || sqlIs(tokens, j, "limit") {
					return true
				}
			}
		case sqlIs(tokens, i, "insert", "into"), sqlIs(tokens, i, "delete", "from"),
			sqlIs(tokens, i, "merge", "into"), rowLockAt(tokens, i), sqlIs(tokens, i, "order", "by"),
			sqlIs(tokens, i, "group", "by"), sqlIs(tokens, i, "values", "("),
			sqlIs(tokens, i, "exists", "("), sqlIs(tokens, i, "is", "null"),
			sqlIs(tokens, i, "is", "not", "null"), sqlIs(tokens, i, "in", "("),
			sqlIs(tokens, i, "create", "table"), sqlIs(tokens, i, "drop", "table"),
			sqlIs(tokens, i, "alter", "table"), sqlIs(tokens, i, "lock", "table"):
			return true
		case t.is("update"), t.is("truncate"), t.is("copy"), t.is("join"), t.is("from"):
			_, end := sqlNameAt(tokens, i+1)
			if end > i+1 && (end == len(tokens) || sqlIs(tokens, end, "set") ||
				sqlIs(tokens, end, "from") || sqlIs(tokens, end, "to") || sqlIs(tokens, end, "where") ||
				sqlIs(tokens, end, "on")) {
				return true
			}
		case t.name():
			name, end := sqlNameAt(tokens, i)
			if sqlIs(tokens, end, "(") {
				switch sqlBaseName(name) {
				case "pg_advisory_lock", "pg_advisory_xact_lock", "pg_advisory_xact_lock_shared",
					"pg_try_advisory_xact_lock", "nextval", "setval", "coalesce":
					return true
				}
			}
			if sqlIs(tokens, end, "=") || sqlIs(tokens, end, "<") || sqlIs(tokens, end, ">") ||
				sqlIs(tokens, end, "!", "=") || sqlIs(tokens, end, ":", ":") {
				return true
			}
		}
	}
	return false
}

package archmap

import "fmt"

// RuntimeSQL records the effects the architecture gate can establish from a
// constant PostgreSQL statement. It is a SQL effect scanner, not an executor.
type RuntimeSQL struct {
	Writes      []SQLWrite
	Routines    []string
	Transaction []string
}

const AuthorizationPredicateMarker = "__ones_archguard_authz_predicate__"

func rowLockAt(tokens []sqlToken, i int) bool {
	return sqlIs(tokens, i, "for", "update") || sqlIs(tokens, i, "for", "share") ||
		sqlIs(tokens, i, "for", "key", "share") || sqlIs(tokens, i, "for", "no", "key", "update")
}

// QueryWriteOrLock identifies legacy projection debt, independently of the
// target builtin allowlist. Runtime ownership checks still reject all DML,
// table locks and calls to routines with registered writes in read packages.
func QueryWriteOrLock(source string) (bool, error) {
	tokens, err := tokenizeSQL(source, 1)
	if err != nil {
		return false, err
	}
	if len(sqlWrites(tokens)) > 0 {
		return true, nil
	}
	for i, tok := range tokens {
		if rowLockAt(tokens, i) || sqlIs(tokens, i, "lock", "table") {
			return true, nil
		}
		if tok.name() && sqlIs(tokens, i+1, "(") {
			switch tok.value {
			case "nextval", "setval", "pg_advisory_lock", "pg_advisory_lock_shared",
				"pg_try_advisory_lock", "pg_try_advisory_lock_shared",
				"pg_advisory_xact_lock", "pg_advisory_xact_lock_shared",
				"pg_try_advisory_xact_lock", "pg_try_advisory_xact_lock_shared":
				return true, nil
			}
		}
	}
	return false, nil
}

func InspectRuntimeSQL(source string, knownRoutines map[string]bool, predicatePositions []int) (RuntimeSQL, error) {
	tokens, err := tokenizeSQL(source, 1)
	if err != nil {
		return RuntimeSQL{}, err
	}
	if err := verifyRuntimePredicates(tokens, predicatePositions); err != nil {
		return RuntimeSQL{}, err
	}
	var result RuntimeSQL
	var statementCount int
	for start := 0; start < len(tokens); {
		end := sqlStatementEnd(tokens, start)
		statement := tokens[start:end]
		start = end + 1
		if len(statement) == 0 {
			continue
		}
		statementCount++
		writes, err := inspectRuntimeStatement(statement)
		if err != nil {
			return RuntimeSQL{}, err
		}
		result.Writes = append(result.Writes, writes...)
		result.Routines = append(result.Routines, sqlRoutineCalls(statement, knownRoutines)...)
		result.Transaction = appendTransactionEffects(result.Transaction, statement)
	}
	if statementCount == 0 {
		return RuntimeSQL{}, fmt.Errorf("empty SQL statement")
	}
	result.Routines = sortedUnique(result.Routines)
	return result, nil
}

// Preserve each operation, including multiple set_config calls in a SELECT.
// The migration ledger counts execution sites and keeps this ordered list in
// the key. Quoted literals and comments cannot contribute effects.
func appendTransactionEffects(ops []string, statement []sqlToken) []string {
	i := runtimeSQLCommand(statement)
	switch {
	case sqlIs(statement, i, "set", "local"):
		ops = append(ops, "SET_LOCAL")
	case sqlIs(statement, i, "savepoint"):
		ops = append(ops, "SAVEPOINT")
	case sqlIs(statement, i, "release", "savepoint"):
		ops = append(ops, "RELEASE_SAVEPOINT")
	case sqlIs(statement, i, "rollback", "to"):
		ops = append(ops, "ROLLBACK_TO")
	}
	for i, tok := range statement {
		if tok.name() && tok.value == "set_config" && sqlIs(statement, i+1, "(") {
			ops = append(ops, "set_config")
		}
	}
	return ops
}

func verifyRuntimePredicates(tokens []sqlToken, positions []int) error {
	for _, offset := range positions {
		index := 0
		for index < len(tokens) && tokens[index].start < offset {
			index++
		}
		if index == len(tokens) || tokens[index].start != offset || !tokens[index].is(AuthorizationPredicateMarker) {
			return fmt.Errorf("authorization SQL predicate must be an independent, unquoted token")
		}
		left := index - 1
		for sqlIs(tokens, left, "(") || sqlIs(tokens, left, "not") {
			left--
		}
		if !sqlIs(tokens, left, "where") && !sqlIs(tokens, left, "on") && !sqlIs(tokens, left, "having") &&
			!sqlIs(tokens, left, "when") && !sqlIs(tokens, left, "and") && !sqlIs(tokens, left, "or") {
			return fmt.Errorf("authorization SQL predicate must begin at a Boolean clause or operator")
		}
		if index+1 < len(tokens) && !endsRuntimePredicate(tokens[index+1]) {
			return fmt.Errorf("authorization SQL predicate must end at a Boolean expression or clause boundary")
		}
		tokens[index].value = "true"
	}
	return nil
}

func endsRuntimePredicate(token sqlToken) bool {
	for _, delimiter := range []string{
		")", ";", "and", "or", "then", "returning", "order", "group", "having",
		"window", "limit", "offset", "fetch", "for", "union", "except", "intersect",
	} {
		if token.is(delimiter) {
			return true
		}
	}
	return false
}

func inspectRuntimeStatement(tokens []sqlToken) ([]SQLWrite, error) {
	command := runtimeSQLCommand(tokens)
	writes := sqlWrites(tokens)
	switch {
	case sqlIs(tokens, command, "select"), sqlIs(tokens, command, "values"):
		if topLevelSQLKeyword(tokens[command+1:], "into") {
			return nil, fmt.Errorf("SELECT INTO changes schema outside the table ownership policy")
		}
	case sqlIs(tokens, command, "insert"), sqlIs(tokens, command, "update"),
		sqlIs(tokens, command, "delete"), sqlIs(tokens, command, "merge"):
		if len(writes) == 0 {
			return nil, fmt.Errorf("cannot establish the %s target table", tokens[command].value)
		}
	case sqlIs(tokens, command, "copy"):
		if len(writes) == 0 && !topLevelSQLKeyword(tokens[command+1:], "to") {
			return nil, fmt.Errorf("cannot establish the COPY target table")
		}
	case sqlIs(tokens, command, "truncate"):
		if topLevelSQLKeyword(tokens[command+1:], "cascade") {
			return nil, fmt.Errorf("TRUNCATE CASCADE has undeclared write targets")
		}
	case sqlIs(tokens, command, "savepoint"), sqlIs(tokens, command, "release", "savepoint"),
		sqlIs(tokens, command, "rollback", "to"):
	case sqlIs(tokens, command, "lock"):
		locked, err := parseRuntimeLockTargets(tokens[command:])
		if err != nil {
			return nil, err
		}
		writes = append(writes, locked...)
	case sqlIs(tokens, command, "set", "local"):
		if !sqlIs(tokens, command+2, "statement_timeout") && !sqlIs(tokens, command+2, "lock_timeout") &&
			!sqlIs(tokens, command+2, "jit") && !sqlIs(tokens, command+2, "plan_cache_mode") &&
			!sqlIs(tokens, command+2, "work_mem") {
			return nil, fmt.Errorf("unreviewed session setting in SQL")
		}
	default:
		if command >= 0 && command < len(tokens) {
			return nil, fmt.Errorf("unsupported SQL command %q", tokens[command].value)
		}
		return nil, fmt.Errorf("cannot resolve the command after WITH")
	}
	return writes, nil
}

func parseRuntimeLockTargets(tokens []sqlToken) ([]SQLWrite, error) {
	line := tokens[0].line
	index := 1
	if sqlIs(tokens, index, "table") {
		index++
	}
	var targets []SQLWrite
	for {
		if sqlIs(tokens, index, "only") {
			index++
		}
		target, next := sqlNameAt(tokens, index)
		if target == "" {
			return nil, fmt.Errorf("cannot establish the LOCK TABLE target")
		}
		targets = append(targets, SQLWrite{Operation: "lock", Table: target, Line: line})
		index = next
		if sqlIs(tokens, index, "*") {
			index++
		}
		if !sqlIs(tokens, index, ",") {
			break
		}
		index++
	}
	if sqlIs(tokens, index, "in") {
		index++
		next, ok := parseRuntimeLockMode(tokens, index)
		if !ok || !sqlIs(tokens, next, "mode") {
			return nil, fmt.Errorf("unsupported LOCK TABLE mode")
		}
		index = next + 1
	}
	if sqlIs(tokens, index, "nowait") {
		index++
	}
	if index != len(tokens) {
		return nil, fmt.Errorf("unexpected LOCK TABLE clause %q", tokens[index].value)
	}
	return targets, nil
}

func parseRuntimeLockMode(tokens []sqlToken, index int) (int, bool) {
	for _, mode := range [][]string{
		{"share", "update", "exclusive"},
		{"share", "row", "exclusive"},
		{"access", "share"},
		{"access", "exclusive"},
		{"row", "share"},
		{"row", "exclusive"},
		{"share"},
		{"exclusive"},
	} {
		if sqlIs(tokens, index, mode...) {
			return index + len(mode), true
		}
	}
	return index, false
}

func runtimeSQLCommand(tokens []sqlToken) int {
	if !sqlIs(tokens, 0, "with") {
		return 0
	}
	index := 1
	if sqlIs(tokens, index, "recursive") {
		index++
	}
	for index < len(tokens) {
		name, next := sqlNameAt(tokens, index)
		if name == "" {
			break
		}
		if sqlIs(tokens, next, "(") {
			next = sqlGroupEnd(tokens, next) + 1
		}
		if !sqlIs(tokens, next, "as") {
			break
		}
		next++
		if sqlIs(tokens, next, "not", "materialized") {
			next += 2
		} else if sqlIs(tokens, next, "materialized") {
			next++
		}
		if !sqlIs(tokens, next, "(") {
			break
		}
		index = sqlGroupEnd(tokens, next) + 1
		if !sqlIs(tokens, index, ",") {
			return index
		}
		index++
	}
	return -1
}

func topLevelSQLKeyword(tokens []sqlToken, keyword string) bool {
	for index := 0; index < len(tokens); index++ {
		switch {
		case sqlIs(tokens, index, keyword):
			return true
		case sqlIs(tokens, index, "("):
			index = sqlGroupEnd(tokens, index)
		}
	}
	return false
}

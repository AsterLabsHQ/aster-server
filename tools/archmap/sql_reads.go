package archmap

import (
	"fmt"
	"strings"
)

// SQLFragmentReads scans relation references in a predicate or SQL template
// that cannot be inspected as a standalone runtime command. If a Go literal
// ends mid-token, return reads from its complete prefix alongside the error.
func SQLFragmentReads(source string) ([]string, error) {
	tokens, err := tokenizeSQL(source, 1)
	return sortedUnique(runtimeReadSources(tokens)), err
}

// SQLTemplateOperand marks an unvalidated string parameter. NUL cannot
// occur in PostgreSQL text and is tokenized as a distinct symbol.
const SQLTemplateOperand = "\x00"

// SQLTemplateReads permits formatting expressions in predicates but requires
// relation names to be static, including quoted and schema-qualified names.
func SQLTemplateReads(source string) ([]string, error) {
	tokens, err := tokenizeSQL(source, 1)
	if err != nil {
		return nil, err
	}
	sources, dynamic := readSources(tokens)
	if dynamic || !templateOperands(tokens, strings.Count(source, SQLTemplateOperand)) {
		return nil, fmt.Errorf("dynamic SQL relation name")
	}
	return sortedUnique(sources), nil
}

// Only accept a raw parameter in a recognizable expression slot. A marker
// hidden in a comment, quoted token or incomplete identifier is not proof.
func templateOperands(tokens []sqlToken, remaining int) bool {
	for i, t := range tokens {
		if !t.is(SQLTemplateOperand) {
			continue
		}
		remaining--
		if sqlIs(tokens, i-2, "substring", "(") && sqlIs(tokens, i+1, "from") {
			continue
		}
		left := i - 1
		for sqlIs(tokens, left, "(") || sqlIs(tokens, left, "not") {
			left--
		}
		if left < 0 && (sqlIs(tokens, i+1, "and") || sqlIs(tokens, i+1, "or")) {
			continue
		}
		if !sqlIs(tokens, left, "=") && !sqlIs(tokens, left, "where") && !sqlIs(tokens, left, "on") &&
			!sqlIs(tokens, left, "having") && !sqlIs(tokens, left, "when") && !sqlIs(tokens, left, "and") && !sqlIs(tokens, left, "or") {
			return false
		}
		if i+1 < len(tokens) && !endsRuntimePredicate(tokens[i+1]) {
			return false
		}
	}
	return remaining == 0
}

func runtimeReadSources(tokens []sqlToken) []string {
	sources, _ := readSources(tokens)
	return sources
}

// SQLReadName maps a tokenized [database.][schema.]relation to the service
// inventory. Conservatively count a matching name in any database or schema.
func SQLReadName(source string) string {
	// sqlNameAt retains quotes around identifiers containing dots or quotes.
	// Each escaped double quote toggles twice, leaving the state unchanged.
	start, quoted := 0, false
	for i, char := range source {
		switch char {
		case '"':
			quoted = !quoted
		case '.':
			if !quoted {
				start = i + 1
			}
		}
	}
	return source[start:]
}

func serviceSQLReads(tokens []sqlToken, known map[string]bool) []string {
	var reads []string
	for _, source := range runtimeReadSources(tokens) {
		if name := SQLReadName(source); known[name] {
			reads = append(reads, name)
		}
	}
	return sortedUnique(reads)
}

// Keep FROM lists, JOIN conditions and expression syntax local to the current
// nesting level. A CTE with the same name as a table can still overcount.
func readSources(tokens []sqlToken) ([]string, bool) {
	type scope struct {
		from, allowUsing, expression bool
	}
	var sources []string
	var dynamic bool
	stack := []scope{{}}
	for i, token := range tokens {
		current := &stack[len(stack)-1]
		switch {
		case token.is("("):
			stack = append(stack, scope{expression: sqlIs(tokens, i-1, "substring") ||
				sqlIs(tokens, i-1, "extract") || sqlIs(tokens, i-1, "trim") ||
				sqlIs(tokens, i-1, "overlay") || sqlIs(tokens, i-1, "position")})
		case token.is("["):
			stack = append(stack, scope{})
		case token.is(")"), token.is("]"):
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
		case i == 0 && token.is("copy") && topLevelSQLKeyword(tokens[1:], "to"):
			// COPY relation [(columns)] TO ... reads the named relation.
			// COPY (query) TO ... is covered by the nested query below.
			if name, _ := sqlNameAt(tokens, 1); name != "" {
				sources = append(sources, name)
			}
		case sqlIs(tokens, i, "delete", "from"), sqlIs(tokens, i, "merge", "into"):
			// Only the first USING after the target introduces a source.
			// JOIN ... USING (columns) and ORDER BY ... USING op never do.
			current.allowUsing = true
		case token.is("where"), token.is("group"), token.is("having"), token.is("order"),
			token.is("window"), token.is("limit"), token.is("offset"), token.is("fetch"),
			token.is("returning"), token.is("union"), token.is("except"), token.is("intersect"),
			token.is("for"), token.is(";"):
			current.from, current.allowUsing = false, false
		case token.is("from") && !current.expression && !sqlIs(tokens, i-1, "delete") && !sqlIs(tokens, i-1, "distinct"),
			token.is("join"), token.is("using") && current.allowUsing, token.is(",") && current.from,
			token.is("table") && !sqlIs(tokens, i-1, "lock") && !sqlIs(tokens, i-1, "truncate"):
			current.from, current.allowUsing = !token.is("table"), false
			next := i + 1
			for sqlIs(tokens, next, "only") || sqlIs(tokens, next, "lateral") || sqlIs(tokens, next, "(") {
				next++
			}
			if sqlIs(tokens, next, "select") || sqlIs(tokens, next, "with") ||
				sqlIs(tokens, next, "table") || sqlIs(tokens, next, "values") {
				continue // Nested queries are scanned in their own scope.
			}
			name, end := sqlNameAt(tokens, next)
			if name == "" || strings.Contains(name, "%") || sqlIs(tokens, end, "%") || sqlIs(tokens, end, ".") {
				dynamic = true
			} else if !sqlIs(tokens, end, "(") {
				sources = append(sources, name)
			}
		}
	}
	return sources, dynamic
}

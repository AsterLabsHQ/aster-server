package archmap

import "strings"

// FileCandidateQueues returns the constant lease names projected into the
// file worker's fifth Scan destination. An unrecognized query returns nil.
func FileCandidateQueues(source string) []string {
	tokens, err := tokenizeSQL(source, 1)
	if err != nil {
		return nil
	}
	for _, t := range tokens {
		if t.is(";") || t.is("union") || t.is("except") || t.is("intersect") {
			return nil
		}
	}
	take := func(words ...string) bool {
		if !sqlIs(tokens, 0, words...) {
			return false
		}
		tokens = tokens[len(words):]
		return true
	}
	// Dollar-quoted strings are opaque. Do not infer the value of E'...'
	// escapes, which the lexer alone cannot decode as PostgreSQL would.
	literal := func() string {
		if len(tokens) == 0 {
			return ""
		}
		t := tokens[0]
		if t.kind != sqlBody && !(t.kind == sqlLiteral && source[t.start] == '\'') {
			return ""
		}
		tokens = tokens[1:]
		return t.value
	}
	if !take("select", "u", ".", "tenant_id", ",", "u", ".", "project_id", ",",
		"u", ".", "id", ",", "u", ".", "state", ",", "q", ".", "queue", ",") {
		return nil
	}
	// Skip later projections, never matching a FROM inside a subquery.
	for len(tokens) > 0 && !tokens[0].is("from") {
		if tokens[0].is("(") {
			end := sqlGroupEnd(tokens, 0)
			if end == len(tokens) {
				return nil
			}
			tokens = tokens[end:]
		}
		tokens = tokens[1:]
	}
	if !take("from", "file_uploads", "u", "cross", "join", "lateral", "(", "select", "case") {
		return nil
	}
	const letters = "abcdefghijklmnopqrstuvwxyz_"
	var names []string
	for take("when") {
		if take("u", ".", "state", "=") {
			if state := literal(); state == "" || strings.Trim(state, letters) != "" {
				return nil
			}
		} else if !take("u", ".", "expires_at", "<", "=", "statement_timestamp", "(", ")") {
			return nil
		}
		if !take("then") {
			return nil
		}
		name := literal()
		if name == "" || strings.Trim(name, letters+"0123456789") != "" {
			return nil
		}
		names = append(names, name)
	}
	if !take("end", "as", "queue", ")", "q", "where") {
		return nil
	}
	if take("u", ".", "state", "not", "in", "(") {
		if literal() != "committed" || !take(",") || literal() != "discarded" || !take(")", "and") {
			return nil
		}
	}
	if !take("q", ".", "queue", "is", "not", "null") || len(tokens) > 0 && !take("and") {
		return nil
	}
	return names
}

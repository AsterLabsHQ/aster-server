package archmap

// SQLFragmentReads scans relation references in a predicate or SQL template
// that cannot be inspected as a standalone runtime command.
func SQLFragmentReads(source string) ([]string, error) {
	tokens, err := tokenizeSQL(source, 1)
	if err != nil {
		return nil, err
	}
	return sortedUnique(runtimeReadSources(tokens)), nil
}

// Keep a FROM-list flag per nesting level so a comma inside a function or
// subquery cannot introduce a relation in its parent query. Names are matched
// against application tables by the caller. A same-named CTE can overcount.
func runtimeReadSources(tokens []sqlToken) []string {
	var sources []string
	from := []bool{false}
	for i, token := range tokens {
		level := len(from) - 1
		switch {
		case token.is("("):
			from = append(from, false)
		case token.is(")"):
			if level > 0 {
				from = from[:level]
			}
		case i == 0 && token.is("copy") && topLevelSQLKeyword(tokens[1:], "to"):
			// COPY relation [(columns)] TO ... reads the named relation.
			// COPY (query) TO ... is covered by the nested query below.
			if name, _ := sqlNameAt(tokens, 1); name != "" {
				sources = append(sources, name)
			}
		case token.is("where"), token.is("group"), token.is("having"), token.is("order"),
			token.is("window"), token.is("limit"), token.is("offset"), token.is("fetch"),
			token.is("returning"), token.is("union"), token.is("except"), token.is("intersect"),
			token.is("for"), token.is(";"):
			from[level] = false
		case token.is("from") && !sqlIs(tokens, i-1, "delete") && !sqlIs(tokens, i-1, "distinct"),
			token.is("join"), token.is("using") && !sqlIs(tokens, i+1, "("),
			token.is(",") && from[level]:
			from[level] = true
			next := i + 1
			for sqlIs(tokens, next, "only") || sqlIs(tokens, next, "lateral") || sqlIs(tokens, next, "(") {
				next++
			}
			name, end := sqlNameAt(tokens, next)
			if name != "" && !sqlIs(tokens, end, "(") && !sqlIs(tokens, next, "select") && !sqlIs(tokens, next, "with") {
				sources = append(sources, name)
			}
		}
	}
	return sources
}

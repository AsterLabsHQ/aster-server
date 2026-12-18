package archmap

import "fmt"

// A modifying CTE can upsert a different table from the outer INSERT. A
// locking clause is likewise local to its own query, even when aliases recur.
func (r *RuntimeSQL) inspectPrivileges(tokens []sqlToken) error {
	type scope struct {
		start  int
		insert string
	}
	stack := []scope{{}}
	for i, t := range tokens {
		current := &stack[len(stack)-1]
		switch {
		case t.is("("):
			stack = append(stack, scope{start: i + 1})
		case t.is(")") && len(stack) > 1:
			stack = stack[:len(stack)-1]
		case t.is(";"):
			*current = scope{start: i + 1}
		case sqlIs(tokens, i, "insert", "into"):
			current.insert = sqlWriteTarget(tokens, i+2)
		case current.insert != "" && (t.is("returning") || sqlIs(tokens, i, "on", "conflict", "(") ||
			sqlIs(tokens, i, "on", "conflict", "on", "constraint")):
			// Returning columns and inferred or named conflict targets need
			// SELECT. A plain INSERT into a foreign audit log does not.
			r.InsertReads = append(r.InsertReads, current.insert)
		case sqlIs(tokens, i, "do", "update"):
			if current.insert == "" {
				return fmt.Errorf("line %d: unresolved ON CONFLICT DO UPDATE target", t.line)
			}
			r.Upserts = append(r.Upserts, current.insert)
		case t.is("for"):
			next := i + 1
			if sqlIs(tokens, next, "no", "key") {
				next += 2
			} else if sqlIs(tokens, next, "key") {
				next++
			}
			if !sqlIs(tokens, next, "share") && !sqlIs(tokens, next, "update") {
				continue
			}
			sources := lockSources(tokens[current.start:i])
			if !sqlIs(tokens, next+1, "of") {
				for _, tables := range sources {
					r.Locks = append(r.Locks, tables...)
				}
				continue
			}
			for pos := next + 2; ; {
				alias, end := sqlNameAt(tokens, pos)
				tables, ok := sources[alias]
				if !ok || alias == "" {
					return fmt.Errorf("line %d: unresolved row lock target %q", t.line, alias)
				}
				r.Locks = append(r.Locks, tables...)
				if !sqlIs(tokens, end, ",") {
					break
				}
				pos = end + 1
			}
		}
	}
	return nil
}

// Only range tables contribute rows. A lock propagates into a derived
// table but not a scalar subquery, EXISTS predicate or WITH definition.
func lockSources(tokens []sqlToken) map[string][]string {
	sources := make(map[string][]string)
	ctes := make(map[string]int)
	skipRuntimeCTEs(tokens, ctes)
	from := false
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		switch {
		case t.is("("):
			i = sqlGroupEnd(tokens, i)
		case t.is("where"), t.is("order"), t.is("limit"), t.is("offset"), t.is("for"):
			from = false
		case t.is("from") && !sqlIs(tokens, i-2, "is", "distinct") && !sqlIs(tokens, i-3, "is", "not", "distinct"),
			t.is("join"), t.is(",") && from:
			from = true
			pos := i + 1
			if sqlIs(tokens, pos, "only") || sqlIs(tokens, pos, "lateral") {
				pos++
			}
			name, end := sqlNameAt(tokens, pos)
			_, cte := ctes[name]
			var tables []string
			switch {
			case sqlIs(tokens, pos, "("):
				end = sqlGroupEnd(tokens, pos)
				group := tokens[pos+1 : end]
				joined := !sqlIs(group, 0, "select") && !sqlIs(group, 0, "with") && !sqlIs(group, 0, "values")
				if joined {
					group = append([]sqlToken{{kind: sqlWord, value: "from"}}, group...)
				}
				for alias, nested := range lockSources(group) {
					if joined && relationAlias(tokens, end+1) == "" {
						sources[alias] = nested
						continue
					}
					tables = append(tables, nested...)
				}
				end++
			case name == "", sqlIs(tokens, end, "("):
				continue
			case cte:
				// An outer locking clause does not propagate into a CTE.
			default:
				tables = []string{name}
			}
			alias := SQLReadName(name)
			if sqlIs(tokens, end, "*") {
				end++
			}
			if explicit := relationAlias(tokens, end); explicit != "" {
				alias = explicit
			}
			sources[alias] = append(sources[alias], tables...)
		}
	}
	return sources
}

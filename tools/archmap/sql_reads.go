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

// SQLTemplateScalar denotes a validated operand (e.g. a column or bind
// parameter). It can occur outside a Boolean clause but cannot name a table.
const SQLTemplateScalar = "\x01"

// SQLTemplateEmpty represents a substitution known to be the empty string.
const SQLTemplateEmpty = "\x02"

// SQLTemplate keeps local names separate from inventory objects. Callers
// may pool CTE definitions across literals, but never pool relation aliases.
type SQLTemplate struct {
	Reads, Targets, Functions, CTEs, Aliases []string
	Locks, SequenceCalls                     []string
}

// InspectSQLTemplate also returns names from the complete prefix of a
// fragment. Intermediate concatenations can end mid-quote or after FROM.
func InspectSQLTemplate(source string, complete bool) (SQLTemplate, error) {
	if strings.Contains(source, SQLTemplateEmpty) {
		source = resolveEmptyParts(source)
	}
	tokens, err := tokenizeSQL(source, 1)
	var result SQLTemplate
	for i, t := range tokens {
		// A CTE fragment can start without WITH or follow a closing
		// parenthesis in a different literal.
		if !t.name() || i > 0 && !sqlIs(tokens, i-1, "with") && !sqlIs(tokens, i-1, "recursive") && !sqlIs(tokens, i-1, ",") {
			continue
		}
		next := i + 1
		if sqlIs(tokens, next, "(") {
			next = sqlGroupEnd(tokens, next) + 1
		}
		if sqlIs(tokens, next, "as", "(") || sqlIs(tokens, next, "as", "materialized", "(") || sqlIs(tokens, next, "as", "not", "materialized", "(") {
			result.CTEs = append(result.CTEs, sqlNamePart(t))
		}
	}
	reads, dynamic := readSources(tokens, &result)
	result.Reads = sortedUnique(reads)
	if complete && err != nil {
		return result, err
	}
	hasOperand := strings.ContainsAny(source, SQLTemplateOperand+SQLTemplateScalar)
	if dynamic && (complete || hasOperand) || hasOperand && !templateOperands(tokens, source, complete) {
		return result, fmt.Errorf("dynamic SQL relation name")
	}
	result.SequenceCalls = sqlRoutineCalls(tokens, sequenceFunctions)
	var privileges RuntimeSQL
	if err := privileges.inspectPrivileges(tokens); err != nil && complete {
		return result, err
	}
	result.Locks = sortedUnique(privileges.Locks)
	return result, nil
}

// Retain an empty name only at the end of a relation slot. Everywhere
// else remove the marker before tokenizing, so split names still coalesce.
func resolveEmptyParts(source string) string {
	tokens, _ := tokenizeSQL(source, 1)
	var out strings.Builder
	start := 0
	for i, t := range tokens {
		if t.value != SQLTemplateEmpty || !sqlIs(tokens, i-1, "from") && !sqlIs(tokens, i-1, "join") {
			continue
		}
		end := t.start + len(SQLTemplateEmpty)
		switch t.kind {
		case sqlQuotedName:
			// Quotes delimit the entire name, unless it qualifies another one.
			if sqlIs(tokens, i+1, ".") {
				continue
			}
			end += 2
		case sqlSymbol:
			if i+1 < len(tokens) && !endsRuntimePredicate(tokens[i+1]) && !sqlIs(tokens, i+1, "where") &&
				!sqlIs(tokens, i+1, "as") && !sqlIs(tokens, i+1, "on") && !sqlIs(tokens, i+1, "join") && !sqlIs(tokens, i+1, ",") {
				continue
			}
		default:
			continue
		}
		out.WriteString(strings.ReplaceAll(source[start:t.start], SQLTemplateEmpty, ""))
		out.WriteString(SQLTemplateEmpty)
		start = end
	}
	out.WriteString(strings.ReplaceAll(source[start:], SQLTemplateEmpty, ""))
	return out.String()
}

// SQLTemplateReads permits formatting expressions in predicates but requires
// relation names to be static, including quoted and schema-qualified names.
func SQLTemplateReads(source string) ([]string, error) {
	result, err := InspectSQLTemplate(source, true)
	if err != nil {
		return nil, err
	}
	return result.Reads, nil
}

// Only accept a raw parameter in a recognizable expression slot. A marker
// hidden in a comment, quoted token or incomplete identifier is not proof.
func templateOperands(tokens []sqlToken, source string, complete bool) bool {
	remaining := strings.Count(source, SQLTemplateOperand) + strings.Count(source, SQLTemplateScalar)
	for i, t := range tokens {
		if !t.is(SQLTemplateOperand) && !t.is(SQLTemplateScalar) {
			continue
		}
		remaining--
		// Dollar signs continue SQL identifiers. A standalone $ before
		// a validated number is the bind position built by authzsql.Param.
		if t.start > 0 && (sqlNameChar(source[t.start-1]) ||
			source[t.start-1] == '$' && !(t.is(SQLTemplateScalar) && sqlIs(tokens, i-1, "$"))) {
			return false
		}
		if t.start+1 < len(source) && (sqlNameChar(source[t.start+1]) || source[t.start+1] == '$') {
			return false
		}
		// The only dynamic qualification allowed is a validated pair of
		// identifiers (authzsql.Column). Neither may supply a relation.
		if sqlIs(tokens, i-1, ".") && !(t.is(SQLTemplateScalar) && sqlIs(tokens, i-2, SQLTemplateScalar)) {
			return false
		}
		// readSources already rejects markers in FROM sources and DELETE
		// targets. Only it has the nesting context to distinguish a scalar
		// FROM in a comparison or a function argument.
		for _, keyword := range []string{"join", "using", "table", "update", "into"} {
			if sqlIs(tokens, i-1, keyword) {
				return false
			}
		}
		// A standalone input can be stored before it gets any SQL context.
		// Once combined, even an intermediate expression must place it.
		if t.is(SQLTemplateScalar) || !complete && len(tokens) == 1 {
			continue
		}
		if sqlIs(tokens, i-2, "substring", "(") && (sqlIs(tokens, i+1, "from") || !complete && i+1 == len(tokens)) {
			continue
		}
		left := i - 1
		opens := 0
		for sqlIs(tokens, left, "(") || sqlIs(tokens, left, "not") {
			if sqlIs(tokens, left, "(") {
				opens++
			}
			left--
		}
		if left < 0 {
			right := i + 1
			for sqlIs(tokens, right, ")") {
				right++
			}
			closed := right - (i + 1)
			// A leading operand needs a Boolean connective or a complete
			// wrapper. A bare parameter could still be an entire query.
			if closed <= opens && (sqlIs(tokens, right, "and") || sqlIs(tokens, right, "or")) ||
				closed > 0 && closed == opens && right == len(tokens) {
				continue
			}
			return false
		}
		if !sqlIs(tokens, left, "=") && !sqlIs(tokens, left, "from") && !sqlIs(tokens, left, "where") && !sqlIs(tokens, left, "on") &&
			!sqlIs(tokens, left, "having") && !sqlIs(tokens, left, "when") && !sqlIs(tokens, left, "and") && !sqlIs(tokens, left, "or") {
			return false
		}
		if i+1 < len(tokens) && !sqlIs(tokens, i+1, "from") && !endsRuntimePredicate(tokens[i+1]) {
			return false
		}
	}
	return remaining == 0
}

func runtimeReadSources(tokens []sqlToken) []string {
	sources, _ := readSources(tokens, nil)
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

// Keep unresolved relations until grant generation. Filtering to known tables
// here would hide FROM reads of sequences, including implicit IDENTITY ones.
func serviceSQLReads(tokens []sqlToken, _ map[string]bool) []string {
	var reads []string
	for _, source := range runtimeReadSources(tokens) {
		reads = append(reads, SQLReadName(source))
	}
	return sortedUnique(reads)
}

func dynamicRelationName(name string, tokens []sqlToken, next int) bool {
	return name == "" || strings.Contains(name, "%") || sqlIs(tokens, next, "%") || sqlIs(tokens, next, ".")
}

// Keep FROM lists, JOIN conditions and expression syntax local to the current
// nesting level. Templates pool CTEs across fragments in their caller.
func readSources(tokens []sqlToken, template *SQLTemplate) ([]string, bool) {
	type scope struct {
		from, allowUsing, expression, revokeExecute bool
		ctes                                        map[string]int
	}
	var sources []string
	var dynamic bool
	copyFrom := -1
	stack := []scope{{}}
	local := func(name string, i int) bool {
		for _, frame := range stack {
			if start, ok := frame.ctes[name]; ok && start <= i {
				return true
			}
		}
		return false
	}
	for i, token := range tokens {
		current := &stack[len(stack)-1]
		switch {
		case template == nil && token.is("with"):
			ctes := make(map[string]int)
			if skipRuntimeCTEs(tokens[i:], ctes) >= 0 {
				for name, offset := range ctes {
					ctes[name] = offset + i
				}
				current.ctes = ctes
			}
		case token.is(";"):
			*current = scope{}
		case sqlIs(tokens, i, "revoke", "execute", "on"), sqlIs(tokens, i, "revoke", "grant", "option", "for", "execute", "on"):
			// FROM in REVOKE EXECUTE introduces grantees, not relations.
			current.revokeExecute = true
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
		case token.is("copy") && (i == 0 || sqlIs(tokens, i-1, ";")):
			// COPY (query) TO is covered by its nested query. COPY table
			// FROM names an input stream or file, not a source relation.
			name, next := sqlNameAt(tokens, i+1)
			if name == "" && sqlIs(tokens, next, "(") {
				continue
			}
			if dynamicRelationName(name, tokens, next) {
				dynamic = true
				continue
			}
			if sqlIs(tokens, next, "(") {
				next = sqlGroupEnd(tokens, next) + 1
			}
			if sqlIs(tokens, next, "to") {
				sources = append(sources, name)
			} else if sqlIs(tokens, next, "from") {
				copyFrom = next
				if template != nil {
					template.Targets = append(template.Targets, name)
				}
			}
		case sqlIs(tokens, i, "delete", "from"), sqlIs(tokens, i, "merge", "into"):
			// Only the first USING after the target introduces a source.
			// JOIN ... USING (columns) and ORDER BY ... USING op never do.
			current.allowUsing = true
		case token.is("where"), token.is("group"), token.is("having"), token.is("order"),
			token.is("window"), token.is("limit"), token.is("offset"), token.is("fetch"),
			token.is("returning"), token.is("union"), token.is("except"), token.is("intersect"),
			token.is("for"), sqlIs(tokens, i, "on", "conflict"):
			current.from, current.allowUsing = false, false
		case template != nil && templateTargetAt(tokens, i):
			if !template.targets(tokens, i) {
				dynamic = true
			}
		case token.is("from") && !current.expression && !current.revokeExecute && i != copyFrom && !sqlIs(tokens, i-1, "delete") &&
			!sqlIs(tokens, i-2, "is", "distinct") && !sqlIs(tokens, i-3, "is", "not", "distinct"),
			token.is("join"), token.is("using") && (current.allowUsing || template != nil && i+1 < len(tokens) && tokens[i+1].name()), token.is(",") && current.from,
			token.is("table") && !sqlIs(tokens, i-1, "lock") && !sqlIs(tokens, i-1, "truncate"):
			current.from, current.allowUsing = !token.is("table"), false
			next := i + 1
			if template != nil && sqlIs(tokens, next, SQLTemplateEmpty) {
				template.alias(tokens, next+1, "")
				continue
			}
			for sqlIs(tokens, next, "only") || sqlIs(tokens, next, "lateral") || sqlIs(tokens, next, "(") {
				next++
			}
			if sqlIs(tokens, next, "select") || sqlIs(tokens, next, "with") ||
				sqlIs(tokens, next, "table") || sqlIs(tokens, next, "values") {
				if template != nil && sqlIs(tokens, next-1, "(") {
					template.alias(tokens, sqlGroupEnd(tokens, next-1)+1, "")
				}
				continue // Nested queries are scanned in their own scope.
			}
			name, end := sqlNameAt(tokens, next)
			if dynamicRelationName(name, tokens, end) {
				dynamic = true
			} else if !sqlIs(tokens, end, "(") {
				if local(name, i) {
					continue
				}
				sources = append(sources, name)
				if template != nil {
					template.alias(tokens, end, name)
				}
			} else if template != nil {
				template.Functions = append(template.Functions, name)
				template.alias(tokens, sqlGroupEnd(tokens, end)+1, name)
			}
		}
	}
	return sources, dynamic
}

// Validate write targets without attributing them as table reads. Exclude
// SELECT row locks and ON CONFLICT DO UPDATE.
func templateTargetAt(tokens []sqlToken, i int) bool {
	return sqlIs(tokens, i, "into") || sqlIs(tokens, i-1, "delete", "from") ||
		sqlIs(tokens, i-1, "lock", "table") || sqlIs(tokens, i-1, "truncate", "table") ||
		sqlIs(tokens, i, "update") && !sqlIs(tokens, i-1, "for") &&
			!sqlIs(tokens, i-3, "for", "no", "key") && !sqlIs(tokens, i-1, "do")
}

func (s *SQLTemplate) targets(tokens []sqlToken, i int) bool {
	for next := i + 1; ; {
		if sqlIs(tokens, next, "only") {
			next++
		}
		name, end := sqlNameAt(tokens, next)
		if dynamicRelationName(name, tokens, end) {
			return false
		}
		s.Targets = append(s.Targets, name)
		if !tokens[i].is("table") {
			s.alias(tokens, end, name)
			return true
		}
		// LOCK TABLE and TRUNCATE TABLE take lists without aliases.
		if sqlIs(tokens, end, "*") {
			end++
		}
		if !sqlIs(tokens, end, ",") {
			return true
		}
		next = end + 1
	}
}

func (s *SQLTemplate) alias(tokens []sqlToken, next int, source string) {
	if name := relationAlias(tokens, next); name != "" && name != source {
		s.Aliases = append(s.Aliases, name)
	}
}

func relationAlias(tokens []sqlToken, next int) string {
	if sqlIs(tokens, next, "as") {
		next++
	} else {
		for _, keyword := range []string{
			"where", "join", "cross", "left", "right", "full", "inner", "natural", "on", "using",
			"group", "order", "having", "limit", "offset", "union", "intersect", "except", "for",
			"set", "returning", "select", "values", "from", "window", "fetch",
		} {
			if sqlIs(tokens, next, keyword) {
				return ""
			}
		}
	}
	if next < len(tokens) && tokens[next].name() {
		return sqlNamePart(tokens[next])
	}
	return ""
}

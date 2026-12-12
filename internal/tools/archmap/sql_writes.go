package archmap

import "strings"

// SQLWrite identifies a mutation target from SQL source. An empty table means
// the source contains a write whose target cannot be resolved statically.
type SQLWrite struct {
	Operation string `yaml:"operation"`
	Table     string `yaml:"table,omitempty"`
	Line      int    `yaml:"line"`
}

// SQLWrites finds direct table mutations in complete statements and SQL fragments.
// It does not treat comments, ordinary string literals, or SELECT row locks as writes.
func SQLWrites(source string) ([]SQLWrite, error) {
	tokens, err := tokenizeSQL(source, 1)
	if err != nil {
		return nil, err
	}
	return sqlWrites(tokens), nil
}

func sqlWrites(tokens []sqlToken) []SQLWrite {
	var writes []SQLWrite
	for index, token := range tokens {
		switch {
		case sqlIs(tokens, index, "insert", "into"), sqlIs(tokens, index, "delete", "from"), sqlIs(tokens, index, "merge", "into"):
			writes = append(writes, SQLWrite{Operation: token.value, Table: sqlWriteTarget(tokens, index+2), Line: token.line})
		case token.is("update") && !sqlIs(tokens, index-1, "do") &&
			!sqlIs(tokens, index-1, "for") && !sqlIs(tokens, index-3, "for", "no", "key"):
			targetIndex := index + 1
			if sqlIs(tokens, targetIndex, "only") {
				targetIndex++
			}
			target, next := sqlNameAt(tokens, targetIndex)
			if target != "" && sqlIs(tokens, next, "*") {
				next++
			}
			if sqlIs(tokens, next, "as") {
				_, next = sqlNameAt(tokens, next+1)
			} else if target != "" && next < len(tokens) && tokens[next].name() && !sqlIs(tokens, next, "set") {
				next++
			}
			if sqlIs(tokens, next, "set") {
				// A format placeholder can precede SET. Do not resolve it as a relation.
				if target == "set" || target == "of" {
					target = ""
				}
				writes = append(writes, SQLWrite{Operation: "update", Table: target, Line: token.line})
			} else if sqlIs(tokens, targetIndex, "%") || targetIndex == len(tokens) {
				writes = append(writes, SQLWrite{Operation: "update", Line: token.line})
			}
		case token.is("truncate"):
			targetIndex := index + 1
			if sqlIs(tokens, targetIndex, "table") {
				targetIndex++
			}
			for {
				if sqlIs(tokens, targetIndex, "only") {
					targetIndex++
				}
				target, next := sqlNameAt(tokens, targetIndex)
				writes = append(writes, SQLWrite{Operation: "truncate", Table: target, Line: token.line})
				if sqlIs(tokens, next, "*") {
					next++
				}
				if !sqlIs(tokens, next, ",") {
					break
				}
				targetIndex = next + 1
			}
		case sqlIs(tokens, index, "copy"):
			target, next := sqlNameAt(tokens, index+1)
			if sqlIs(tokens, next, "(") {
				next = sqlGroupEnd(tokens, next) + 1
			}
			if sqlIs(tokens, next, "from") {
				writes = append(writes, SQLWrite{Operation: "copy", Table: target, Line: token.line})
			}
		}
	}
	return writes
}

func sqlWriteTarget(tokens []sqlToken, index int) string {
	if sqlIs(tokens, index, "only") {
		index++
	}
	target, _ := sqlNameAt(tokens, index)
	return target
}

// SQLRoutineCalls returns calls to named routines in the supplied inventory.
// A new module cannot use a routine call to bypass ownership of the routine's writes.
func SQLRoutineCalls(source string, known map[string]bool) ([]string, error) {
	tokens, err := tokenizeSQL(source, 1)
	if err != nil {
		return nil, err
	}
	return sqlRoutineCalls(tokens, known), nil
}

func sqlRoutineCalls(tokens []sqlToken, known map[string]bool) []string {
	var calls []string
	for index, token := range tokens {
		if !token.name() || sqlIs(tokens, index-1, ".") {
			continue
		}
		name, next := sqlNameAt(tokens, index)
		name = sqlBaseName(name)
		if known[name] && sqlIs(tokens, next, "(") {
			calls = append(calls, name)
		}
	}
	return sortedUnique(calls)
}

func sqlReads(tokens []sqlToken, known map[string]bool) []string {
	var reads []string
	for index, token := range tokens {
		// FROM also occurs in DELETE, SELECT and expression syntax.
		// Known relation names and the call check keep function calls out of this list.
		if !token.is("from") && !token.is("join") && !token.is("using") {
			continue
		}
		name, next := sqlNameAt(tokens, index+1)
		name = sqlBaseName(name)
		if known[name] && !sqlIs(tokens, next, "(") {
			reads = append(reads, name)
		}
	}
	return sortedUnique(reads)
}

func sqlFormatObject(token sqlToken) string {
	return strings.ReplaceAll(token.value, "%I.", "")
}

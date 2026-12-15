package archmap

import (
	"fmt"
	"slices"
	"strings"
)

// sqlProcedureBody parses a DO or CREATE [OR REPLACE] FUNCTION/PROCEDURE
// at the start of tokens. Ignore unrelated CREATE statements and upserts.
func sqlProcedureBody(file string, tokens []sqlToken) ([]sqlToken, error) {
	i := 1
	switch {
	case sqlIs(tokens, 0, "do"):
		if sqlIs(tokens, i, "language") {
			i += 2
		} else if i == len(tokens) || tokens[i].kind != sqlBody && tokens[i].kind != sqlLiteral && !sqlIs(tokens, i, "u", "&") {
			// DO also occurs in ON CONFLICT, rules and column aliases.
			return nil, nil
		}
	case sqlIs(tokens, 0, "create"):
		if sqlIs(tokens, i, "or", "replace") {
			i += 2
		}
		if !sqlIs(tokens, i, "function") && !sqlIs(tokens, i, "procedure") {
			return nil, nil
		}
		// Skip arguments and RETURNS TABLE columns, including default expressions.
		for i++; i < len(tokens); i++ {
			if tokens[i].is("(") {
				i = sqlGroupEnd(tokens, i)
				continue
			}
			if tokens[i].is("as") {
				i++
				break
			}
			if sqlIs(tokens, i, "begin", "atomic") || tokens[i].is("return") {
				// Only the unchanged automation_extract_node_plan_dates
				// in the two baseline inventories uses SQL-standard syntax.
				const baselineDefinition = "b2b39fdf2687fd2385ce8ad8419601203093fdcc9c01b6dd466f9bc2ac8acaea"
				if (file == ActiveBaselineSQL || file == FrozenBaselineSQL) && sqlDefinitionHash(tokens) == baselineDefinition {
					return tokens[i:], nil
				}
				break
			}
		}
	default:
		return nil, nil
	}
	if i >= len(tokens) || tokens[i].kind != sqlBody || sqlIs(tokens, i+1, ",") ||
		i+1 < len(tokens) && tokens[i+1].kind == sqlLiteral {
		return nil, fmt.Errorf("line %d: use dollar quoting for procedure bodies", tokens[0].line)
	}
	return tokenizeSQL(tokens[i].value, tokens[i].line)
}

func inspectSQLFunction(definition sqlDefinition, owner string, relations, routines map[string]bool, reads sqlReadScanner) (SQLFunction, error) {
	tokens := definition.tokens
	bodyStart := sqlGroupEnd(tokens, definition.start)
	source := definition.location(tokens[0].line)
	if !sqlIs(tokens, definition.start, "(") || bodyStart >= len(tokens) {
		return SQLFunction{}, fmt.Errorf("%s: cannot resolve signature of %s", source, definition.name)
	}
	routine := SQLFunction{
		Name: definition.name, Owner: owner, Source: source,
		Signature:        definition.name + "(" + sqlDisplay(tokens[definition.start+1:bodyStart]) + ")",
		DefinitionSHA256: sqlDefinitionHash(tokens),
	}
	body, err := sqlProcedureBody(definition.file, tokens)
	if err != nil {
		return SQLFunction{}, fmt.Errorf("%s in %s: %w", source, definition.name, err)
	}
	for index := bodyStart + 1; index < len(tokens); index++ {
		if definition.service && sqlIs(tokens, index, "security", "definer") {
			return SQLFunction{}, fmt.Errorf("%s: service grants forbid SECURITY DEFINER function %s", source, definition.name)
		}
		if sqlIs(tokens, index, "language") {
			routine.Language, _ = sqlNameAt(tokens, index+1)
		}
		if sqlIs(tokens, index, "begin", "atomic") || sqlIs(tokens, index, "return") {
			break
		}
	}
	if routine.Language == "" || len(body) == 0 {
		return SQLFunction{}, fmt.Errorf("%s: unresolved body or language of %s", source, definition.name)
	}
	routine.Writes = sqlWrites(body)
	routine.Reads = reads(body, relations)
	routine.Calls = sqlRoutineCalls(body, routines)
	var privileges *RuntimeSQL
	if definition.service {
		privileges = &routine.privileges
		if err := privileges.inspectPrivileges(body); err != nil {
			return SQLFunction{}, fmt.Errorf("%s: %w", definition.name, err)
		}
	}
	for index := range body {
		if sqlIs(body, index, "new", ".") && sqlIs(body, index+3, ":", "=") || sqlIs(body, index, "into", "new", ".") {
			routine.MutatesNew = true
		}
		if !dynamicExecuteAt(body, index) {
			continue
		}
		dynamic, writes, err := inspectDynamicSQL(definition.file, body, index, relations, routines, reads, privileges)
		if err != nil {
			return SQLFunction{}, fmt.Errorf("%s: %w", definition.name, err)
		}
		routine.Reads = append(routine.Reads, dynamic.Reads...)
		routine.Calls = append(routine.Calls, dynamic.Calls...)
		routine.Writes = append(routine.Writes, writes...)
		routine.Dynamic = append(routine.Dynamic, dynamic)
	}
	routine.Reads = sortedUnique(routine.Reads)
	routine.Calls = sortedUnique(routine.Calls)
	for _, write := range routine.Writes {
		if !relations[SQLReadName(write.Table)] {
			return SQLFunction{}, fmt.Errorf("%s: function %s has unresolved write target %q", definition.location(write.Line), definition.name, write.Table)
		}
	}
	return routine, nil
}

// Both the migration gate and the function inventory must distinguish
// PL/pgSQL EXECUTE from a privilege or a trigger action.
func dynamicExecuteAt(tokens []sqlToken, i int) bool {
	if !tokens[i].is("execute") {
		return false
	}
	if sqlIs(tokens, i+1, "on") && (sqlIs(tokens, i-1, "grant") || sqlIs(tokens, i-1, "revoke") ||
		sqlIs(tokens, i-4, "revoke", "grant", "option", "for")) {
		return false
	}
	if sqlIs(tokens, i+1, "function") || sqlIs(tokens, i+1, "procedure") {
		for j := i - 1; j >= 0 && !tokens[j].is(";"); j-- {
			if !tokens[j].is("create") {
				continue
			}
			start := j + 1
			if sqlIs(tokens, start, "or", "replace") {
				start += 2
			}
			return !sqlIs(tokens, start, "trigger") && !sqlIs(tokens, start, "constraint", "trigger") &&
				!sqlIs(tokens, start, "event", "trigger")
		}
	}
	return true
}

func inspectDynamicSQL(path string, body []sqlToken, index int, relations, routines map[string]bool, reads sqlReadScanner, privileges *RuntimeSQL) (SQLDynamic, []SQLWrite, error) {
	templateIndex := index + 1
	if sqlIs(body, templateIndex, "format", "(") {
		templateIndex += 2
	}
	line := body[index].line
	if templateIndex >= len(body) || body[templateIndex].kind != sqlLiteral {
		return SQLDynamic{}, nil, fmt.Errorf("%s: EXECUTE has no statically inspectable template", sqlFileAt(path, line))
	}
	template := body[templateIndex]
	tokens, err := tokenizeSQL(sqlFormatObject(template), template.line)
	if err != nil {
		return SQLDynamic{}, nil, err
	}
	if privileges != nil {
		if err := privileges.inspectPrivileges(tokens); err != nil {
			return SQLDynamic{}, nil, err
		}
	}
	entry := SQLDynamic{
		Line: line, Template: strings.Join(strings.Fields(template.value), " "),
		Reads: reads(tokens, relations), Calls: sqlRoutineCalls(tokens, routines),
	}
	writes := sqlWrites(tokens)
	for writeIndex := range writes {
		write := &writes[writeIndex]
		if write.Table == "" && (sqlIs(body, templateIndex+1, "|", "|", "projection") ||
			sqlIs(body, templateIndex+1, ",", "projection")) {
			write.Table = dynamicProjectionName(body, index)
		}
		if !relations[SQLReadName(write.Table)] {
			return SQLDynamic{}, nil, fmt.Errorf("%s: unresolved dynamic write in %s", sqlFileAt(path, line), entry.Template)
		}
		entry.Writes = append(entry.Writes, write.Table)
	}
	entry.Writes = sortedUnique(entry.Writes)
	return entry, writes, nil
}

// The baseline computes the two mutable projection names from a constant
// relation and TG_TABLE_SCHEMA. Fail on a new unresolved form instead of
// silently reporting a write without an owner.
func dynamicProjectionName(tokens []sqlToken, before int) string {
	for index := 0; index+7 < before; index++ {
		if sqlIs(tokens, index, "projection", "text", ":", "=", "format", "(") &&
			tokens[index+6].kind == sqlLiteral && sqlIs(tokens, index+7, ",", "tg_table_schema", ")") {
			return sqlFormatObject(tokens[index+6])
		}
	}
	return ""
}

func collectSQLRoutineWrites(functions []SQLFunction) map[string][]string {
	writesByName := make(map[string][]string)
	callsByName := make(map[string][]string)
	for _, function := range functions {
		for _, write := range function.Writes {
			writesByName[function.Name] = append(writesByName[function.Name], SQLReadName(write.Table))
		}
		callsByName[function.Name] = append(callsByName[function.Name], function.Calls...)
	}
	result := make(map[string][]string)
	for function := range callsByName {
		seen := make(map[string]bool)
		var visit func(string)
		visit = func(name string) {
			if seen[name] {
				return
			}
			seen[name] = true
			result[function] = append(result[function], writesByName[name]...)
			for _, called := range callsByName[name] {
				visit(called)
			}
		}
		visit(function)
		result[function] = sortedUnique(result[function])
	}
	return result
}

func inspectSQLTrigger(definition sqlDefinition, tables, routines, tiers map[string]string, allWrites map[string][]string, newRowWrites map[string]bool) (SQLTrigger, error) {
	tokens := definition.tokens
	trigger := SQLTrigger{
		Name: definition.name, Tier: tiers[definition.name], Source: definition.location(tokens[0].line),
		DefinitionSHA256: sqlDefinitionHash(tokens), Scope: "statement",
	}
	for index := definition.start; index < len(tokens); index++ {
		switch {
		case trigger.Table == "" && sqlIs(tokens, index, "on"):
			name, _ := sqlNameAt(tokens, index+1)
			trigger.Table = SQLReadName(name)
			trigger.Owner = tables[trigger.Table]
			trigger.Events = sqlDisplay(tokens[definition.start:index])
		case sqlIs(tokens, index, "for", "each", "row"):
			trigger.Scope = "row"
		case sqlIs(tokens, index, "execute", "function"), sqlIs(tokens, index, "execute", "procedure"):
			name, _ := sqlNameAt(tokens, index+2)
			trigger.Function = SQLReadName(name)
			trigger.FunctionOwner = routines[trigger.Function]
			trigger.Writes = slices.Clone(allWrites[trigger.Function])
			trigger.MutatesNew = newRowWrites[trigger.Function]
		}
	}
	if trigger.Tier == "" || trigger.Owner == "" || trigger.FunctionOwner == "" {
		return SQLTrigger{}, fmt.Errorf("%s: trigger %s lacks a tier, table owner or function owner", trigger.Source, trigger.Name)
	}
	if trigger.MutatesNew {
		trigger.Writes = sortedUnique(append(trigger.Writes, trigger.Table))
	}
	return trigger, nil
}

func inspectSQLForeignKeys(definition sqlDefinition, owners map[string]string) ([]SQLForeignKey, error) {
	var keys []SQLForeignKey
	tokens := definition.tokens
	start, end := definition.start, len(tokens)
	if sqlIs(tokens, start, "(") {
		end = sqlGroupEnd(tokens, start)
		start++
	}
	depth := 0
	for index := start; index <= end; index++ {
		if index == end || depth == 0 && sqlIs(tokens, index, ",") {
			items, err := inspectSQLForeignKeyPart(definition, tokens[start:index], owners)
			if err != nil {
				return nil, err
			}
			keys = append(keys, items...)
			start = index + 1
		} else if sqlIs(tokens, index, "(") {
			depth++
		} else if sqlIs(tokens, index, ")") {
			depth--
		}
	}
	return keys, nil
}

func inspectSQLForeignKeyPart(definition sqlDefinition, tokens []sqlToken, owners map[string]string) ([]SQLForeignKey, error) {
	var keys []SQLForeignKey
	var constraint string
	var columns []string
	for index := range tokens {
		switch {
		case sqlIs(tokens, index, "constraint"):
			constraint, _ = sqlNameAt(tokens, index+1)
		case sqlIs(tokens, index, "foreign", "key"):
			columns, _ = sqlColumnList(tokens, index+2)
		case sqlIs(tokens, index, "references"):
			if len(columns) == 0 {
				column, _ := sqlNameAt(tokens, 0)
				columns = []string{column}
			}
			key, err := inspectSQLForeignKeyReference(definition, constraint, columns, tokens[index:], owners)
			if err != nil {
				return nil, err
			}
			keys = append(keys, key)
		}
	}
	return keys, nil
}

func inspectSQLForeignKeyReference(definition sqlDefinition, constraint string, columns []string, tokens []sqlToken, owners map[string]string) (SQLForeignKey, error) {
	referenced, next := sqlNameAt(tokens, 1)
	referenced = SQLReadName(referenced)
	refColumns, next := sqlColumnList(tokens, next)
	key := SQLForeignKey{
		Table: definition.name, Owner: owners[definition.name], Columns: slices.Clone(columns), Constraint: constraint,
		Referenced: referenced, ReferencedOwner: owners[referenced], ReferencedColumns: refColumns,
		OnDelete: "no action", OnUpdate: "no action", Source: definition.location(tokens[0].line),
	}
	if key.Owner == "" || key.ReferencedOwner == "" || slices.Contains(columns, "") {
		return SQLForeignKey{}, fmt.Errorf("%s: unresolved foreign key %s → %s", key.Source, definition.name, referenced)
	}
	for index := next; index < len(tokens); index++ {
		switch {
		case sqlIs(tokens, index, "on", "delete"):
			action, end := sqlReferentialAction(tokens, index+2)
			key.OnDelete = action
			key.DeleteSets, _ = sqlColumnList(tokens, end)
		case sqlIs(tokens, index, "on", "update"):
			key.OnUpdate, _ = sqlReferentialAction(tokens, index+2)
		case sqlIs(tokens, index, "deferrable") && !sqlIs(tokens, index-1, "not"):
			key.Deferrability = "initially immediate"
			if sqlIs(tokens, index+1, "initially", "deferred") {
				key.Deferrability = "initially deferred"
			}
		}
	}
	return key, nil
}

func sqlReferentialAction(tokens []sqlToken, index int) (string, int) {
	switch {
	case sqlIs(tokens, index, "cascade"):
		return "cascade", index + 1
	case sqlIs(tokens, index, "restrict"):
		return "restrict", index + 1
	case sqlIs(tokens, index, "set", "null"), sqlIs(tokens, index, "set", "default"):
		return sqlDisplay(tokens[index : index+2]), index + 2
	default:
		return "no action", index + 2
	}
}

func mutatingSQLAction(action string) bool {
	return action == "cascade" || strings.HasPrefix(action, "set ")
}

func sqlColumnList(tokens []sqlToken, index int) ([]string, int) {
	if !sqlIs(tokens, index, "(") {
		return nil, index
	}
	end := sqlGroupEnd(tokens, index)
	var columns []string
	for position := index + 1; position < end; position++ {
		if tokens[position].name() {
			columns = append(columns, tokens[position].value)
		}
	}
	return columns, end + 1
}

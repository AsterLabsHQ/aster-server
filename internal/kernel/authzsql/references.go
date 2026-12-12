// Package authzsql builds PostgreSQL work-item authorization predicates. It
// uses caller-bound values and validated identifiers, and does not query the database.
package authzsql

import (
	"strconv"
	"strings"
)

// Alias is a bare SQL relation alias. Construct it with Table.
type Alias struct{ name string }

// Table accepts only ASCII identifiers short enough to avoid PostgreSQL identifier
// truncation. The alias must describe a relation in the caller's query.
func Table(alias string) Alias {
	return Alias{name: identifier(alias)}
}

func (alias Alias) sql() string {
	if alias.name == "" {
		panic("authzsql: missing table alias")
	}
	return alias.name
}

func identifier(name string) string {
	if len(name) == 0 || len(name) > 63 {
		panic("authzsql: invalid identifier length")
	}
	for index := range len(name) {
		ch := name[index]
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch == '_' || index > 0 && ch >= '0' && ch <= '9') {
			panic("authzsql: invalid identifier")
		}
	}
	return name
}

// Value represents one caller-supplied SQL operand, without a raw fragment constructor.
type Value struct {
	text  string
	alias Alias
}

func (value Value) sql() string {
	if value.text == "" {
		panic("authzsql: missing operand")
	}
	return value.text
}

// Param references an existing bind position. It does not add a query argument.
func Param(position int) Value {
	if position <= 0 {
		panic("authzsql: invalid parameter position")
	}
	return Value{text: "$" + strconv.Itoa(position)}
}

// Column references a column of an existing SQL relation.
func Column(alias Alias, name string) Value {
	return Value{text: alias.sql() + "." + identifier(name), alias: alias}
}

// Ref accepts the scalar forms emitted by the existing query builders:
// placeholders, optionally cast to boolean, qualified columns, a role comparison,
// and fixed boolean or no-member values. Query values belong in the argument list.
func Ref(reference string) Value {
	switch reference {
	case "true", "false", "''", "''::text", "NULL::text":
		return Value{text: reference}
	}
	if number, found := strings.CutPrefix(reference, "$"); found {
		number, _ = strings.CutSuffix(number, "::boolean")
		position, err := strconv.Atoi(number)
		if err != nil || position <= 0 || strconv.Itoa(position) != number {
			panic("authzsql: invalid parameter reference")
		}
		return Value{text: reference}
	}
	alias, name, found := strings.Cut(reference, ".")
	if !found {
		panic("authzsql: expected a scalar reference")
	}
	table := Table(alias)
	if name == "role='admin'" || name == "role = 'admin'" {
		return Value{text: reference, alias: table}
	}
	return Column(table, name)
}

func preventShadow(alias Alias, reserved ...string) {
	for _, name := range reserved {
		if strings.EqualFold(alias.name, name) {
			panic("authzsql: caller alias shadows a predicate relation")
		}
	}
}

// Rule addresses a JSON work-item action rule in the caller's query.
type Rule struct{ reference Value }

// RuleColumn addresses a stored or projected JSON rule.
func RuleColumn(alias Alias, column string) Rule {
	return Rule{reference: Column(alias, column)}
}

// Action identifies a supported key in an entity type's action policy object.
type Action uint8

const (
	Export Action = iota + 1
	TeamWorkload
	Update
)

// ActionPolicy references an entity type's current policy for action.
func ActionPolicy(entityType Alias, action Action) Rule {
	var key string
	switch action {
	case Export:
		key = "export"
	case TeamWorkload:
		key = "teamWorkload"
	case Update:
		key = "update"
	default:
		panic("authzsql: invalid work-item action")
	}
	policy := Column(entityType, "action_policy")
	policy.text += "->'" + key + "'"
	return Rule{reference: policy}
}

// Parenthesized groups the rule when embedding it in a larger predicate.
func (rule Rule) Parenthesized() Rule {
	rule.reference.text = "(" + rule.SQL() + ")"
	return rule
}

// SQL renders the rule reference for caller-owned JSON predicates.
func (rule Rule) SQL() string { return rule.reference.sql() }

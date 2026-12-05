package archmap

import (
	"fmt"
	"strings"
)

type sqlKind uint8

const (
	sqlWord sqlKind = iota
	sqlQuotedName
	sqlLiteral
	sqlBody
	sqlSymbol
)

type sqlToken struct {
	kind  sqlKind
	value string
	line  int
	start int
}

func (token sqlToken) is(text string) bool {
	return (token.kind == sqlWord || token.kind == sqlSymbol) && token.value == text
}

func (token sqlToken) name() bool {
	return token.kind == sqlWord || token.kind == sqlQuotedName
}

// tokenizeSQL keeps literals opaque, including dollar-quoted procedure bodies.
// Callers that understand a body or dynamic statement can tokenize its contents separately.
func tokenizeSQL(source string, line int) ([]sqlToken, error) {
	var tokens []sqlToken
	for offset := 0; offset < len(source); {
		start := offset
		char := source[offset]
		var token sqlToken
		token.line = line
		token.start = start
		switch {
		case strings.ContainsRune(" \t\r\n\f\v", rune(char)):
			offset++
			if char == '\n' {
				line++
			}
			continue
		case strings.HasPrefix(source[offset:], "--"):
			skip := strings.IndexByte(source[offset:], '\n')
			if skip < 0 {
				return tokens, nil
			}
			offset += skip
			continue
		case strings.HasPrefix(source[offset:], "/*"):
			end, err := sqlCommentEnd(source, offset+2)
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", line, err)
			}
			line += strings.Count(source[offset:end], "\n")
			offset = end
			continue
		case char == '\'' || char == '"' || (char == 'e' || char == 'E') && offset+1 < len(source) && source[offset+1] == '\'':
			escaped := char == 'e' || char == 'E'
			if escaped {
				offset++
				char = '\''
			}
			value, end, err := sqlQuoted(source, offset, char, escaped)
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", line, err)
			}
			token.kind = sqlLiteral
			if char == '"' {
				token.kind = sqlQuotedName
			}
			token.value = value
			offset = end
		case char == '$':
			tag := sqlDollarTag(source[offset:])
			if tag == "" {
				token.kind, token.value = sqlSymbol, "$"
				offset++
				break
			}
			content := offset + len(tag)
			delta := strings.Index(source[content:], tag)
			if delta < 0 {
				return nil, fmt.Errorf("line %d: unterminated dollar quote %s", line, tag)
			}
			token.kind, token.value = sqlBody, source[content:content+delta]
			offset = content + delta + len(tag)
		case sqlNameStart(char):
			offset++
			for offset < len(source) && (sqlNameChar(source[offset]) || source[offset] == '$') {
				offset++
			}
			token.kind, token.value = sqlWord, strings.ToLower(source[start:offset])
		default:
			offset++
			token.kind, token.value = sqlSymbol, source[start:offset]
		}
		line += strings.Count(source[start:offset], "\n")
		tokens = append(tokens, token)
	}
	return tokens, nil
}

func sqlNameStart(char byte) bool {
	return char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char == '_' || char >= 0x80
}

func sqlNameChar(char byte) bool {
	return sqlNameStart(char) || char >= '0' && char <= '9'
}

func sqlDollarTag(source string) string {
	if len(source) < 2 {
		return ""
	}
	if source[1] == '$' {
		return "$$"
	}
	if !sqlNameStart(source[1]) {
		return ""
	}
	for offset := 2; offset < len(source); offset++ {
		if source[offset] == '$' {
			return source[:offset+1]
		}
		if !sqlNameChar(source[offset]) {
			return ""
		}
	}
	return ""
}

func sqlQuoted(source string, offset int, quote byte, escapes bool) (string, int, error) {
	var value strings.Builder
	for i := offset + 1; i < len(source); i++ {
		next := i + 1
		switch {
		case source[i] == quote:
			if next == len(source) || source[next] != quote {
				return value.String(), next, nil
			}
			value.WriteByte(quote)
			i++
		case escapes && source[i] == '\\' && next < len(source):
			value.WriteByte(source[next])
			i++
		default:
			value.WriteByte(source[i])
		}
	}
	return "", 0, fmt.Errorf("unterminated quoted SQL value")
}

func sqlCommentEnd(source string, offset int) (int, error) {
	depth := 1
	for offset < len(source) {
		switch {
		case strings.HasPrefix(source[offset:], "/*"):
			depth++
			offset += 2
		case strings.HasPrefix(source[offset:], "*/"):
			depth--
			offset += 2
			if depth == 0 {
				return offset, nil
			}
		default:
			offset++
		}
	}
	return 0, fmt.Errorf("unterminated SQL block comment")
}

func sqlIs(tokens []sqlToken, index int, words ...string) bool {
	if index < 0 || index+len(words) > len(tokens) {
		return false
	}
	for _, word := range words {
		if !tokens[index].is(word) {
			return false
		}
		index++
	}
	return true
}

func sqlNameAt(tokens []sqlToken, index int) (string, int) {
	if index >= len(tokens) || !tokens[index].name() {
		return "", index
	}
	name := sqlNamePart(tokens[index])
	index++
	for sqlIs(tokens, index, ".") && index+1 < len(tokens) && tokens[index+1].name() {
		name += "." + sqlNamePart(tokens[index+1])
		index += 2
	}
	return name, index
}

func sqlNamePart(token sqlToken) string {
	// Preserve a quoted dot as part of the identifier. It is not a schema separator.
	if token.kind == sqlQuotedName && strings.ContainsAny(token.value, ".\"") {
		return "\"" + strings.ReplaceAll(token.value, "\"", "\"\"") + "\""
	}
	return token.value
}

func sqlBaseName(name string) string {
	if index := strings.LastIndexByte(name, '.'); index >= 0 {
		return name[index+1:]
	}
	return name
}

func sqlGroupEnd(tokens []sqlToken, start int) int {
	depth := 0
	for index := start; index < len(tokens); index++ {
		switch {
		case tokens[index].is("("):
			depth++
		case tokens[index].is(")"):
			depth--
			if depth == 0 {
				return index
			}
		}
	}
	return len(tokens)
}

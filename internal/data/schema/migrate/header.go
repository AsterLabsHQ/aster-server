package migrate

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ParseHeader reads migration directives for both the executor and archmap.
// Only line comments before the first SQL token can declare options.
func ParseHeader(source string) (map[string]string, string, error) {
	options := make(map[string]string)
	body := strings.TrimSpace(source)
	for {
		switch {
		case body == "":
			return nil, "", errors.New("missing migration SQL")
		case strings.HasPrefix(body, "/*"):
			rest, err := afterBlockComment(body[2:])
			if err != nil {
				return nil, "", err
			}
			body = strings.TrimSpace(rest)
		case strings.HasPrefix(body, "--"):
			line, rest, _ := strings.Cut(body[2:], "\n")
			body = strings.TrimSpace(rest)
			directive, ok := strings.CutPrefix(strings.TrimSpace(line), "aster:")
			if !ok {
				continue
			}
			key, value, ok := strings.Cut(directive, "=")
			if !ok || value == "" || options[key] != "" {
				return nil, "", fmt.Errorf("invalid or duplicate directive %q", line)
			}
			switch key {
			case "phase", "min-compatible-version", "index-definition", "template-version":
			case "no-transaction":
				if value != "true" && value != "false" {
					return nil, "", errors.New("invalid no-transaction flag")
				}
			default:
				return nil, "", fmt.Errorf("unknown directive %q", key)
			}
			options[key] = value
		default:
			if strings.Contains(body, "aster:") {
				if err := checkBodyComments(body); err != nil {
					return nil, "", err
				}
			}
			return options, body, nil
		}
	}
}

func afterBlockComment(s string) (string, error) {
	depth := 1
	for i := 0; i+1 < len(s); i++ {
		switch s[i : i+2] {
		case "/*":
			depth++
			i++
		case "*/":
			depth--
			if depth == 0 {
				return s[i+2:], nil
			}
			i++
		}
	}
	return "", errors.New("unterminated migration comment")
}

// Consume identifiers whole so embedded dollar signs cannot open a quote.
const nameStart = `[a-zA-Z_\x80-\x{10FFFF}]`

var commentOrQuote = regexp.MustCompile(
	`--|/\*|[Ee]'(?:[^'\\]|\\(?s:.)|'')*'|'(?:[^']|'')*'|"(?:[^"]|"")*"|` +
		`\$(?:` + nameStart + `(?:` + nameStart + `|[0-9])*)?\$|` +
		nameStart + `(?:` + nameStart + `|[0-9$])*`)

func checkBodyComments(s string) error {
	for {
		loc := commentOrQuote.FindStringIndex(s)
		if loc == nil {
			return nil
		}
		token := s[loc[0]:loc[1]]
		s = s[loc[1]:]
		switch {
		case token == "--":
			line, rest, _ := strings.Cut(s, "\n")
			if strings.HasPrefix(strings.TrimSpace(line), "aster:") {
				return errors.New("misplaced migration header")
			}
			s = rest
		case token == "/*":
			rest, err := afterBlockComment(s)
			if err != nil {
				return err
			}
			s = rest
		case token[0] == '$':
			_, rest, ok := strings.Cut(s, token)
			if !ok {
				return errors.New("unterminated migration dollar quote")
			}
			s = rest
		}
	}
}

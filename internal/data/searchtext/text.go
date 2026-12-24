// Package searchtext derives the two forms of a text that search needs: the
// readable text that a result shows, and its normalized form, which the index
// stores and queries are compared with. The index and the queries share it, so
// both always normalize in the same way.
package searchtext

import (
	"bytes"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mozillazg/go-pinyin"
	"github.com/yuin/goldmark"
	"golang.org/x/net/html"
	"golang.org/x/text/unicode/norm"
)

// Readable returns the text without Markdown markup and with single spaces.
// Letters keep their case and form.
func Readable(raw string, rich bool) (string, error) {
	if !rich {
		return collapse(raw), nil
	}
	var rendered bytes.Buffer
	if err := goldmark.Convert([]byte(raw), &rendered); err != nil {
		return "", err
	}
	var plain strings.Builder
	tokens := html.NewTokenizer(&rendered)
	for kind := tokens.Next(); kind != html.ErrorToken; kind = tokens.Next() {
		switch kind {
		case html.TextToken:
			plain.Write(tokens.Text())
		case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
			tag, _ := tokens.TagName()
			switch string(tag) {
			case "hr", "br", "p", "li", "pre", "td", "th", "h1", "h2", "h3", "h4", "h5", "h6":
				plain.WriteByte(' ')
			case "img":
				for name, value, more := tokens.TagAttr(); name != nil; name, value, more = tokens.TagAttr() {
					if string(name) == "alt" {
						plain.Write(value)
						break
					}
					if !more {
						break
					}
				}
			}
		}
	}
	return collapse(plain.String()), nil
}

// Normalize returns the form in which texts are compared.
func Normalize(value string) string {
	return collapse(strings.ToLower(norm.NFKC.String(value)))
}

func collapse(value string) string {
	return strings.Join(strings.FieldsFunc(value, isSpace), " ")
}

func isSpace(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }

// Span is a range of code points with an exclusive end.
type Span struct{ Start, End int }

// Align normalizes a text and returns, for each code point of the result, the
// code points of the text that it comes from. Normalization can join several
// code points into one or split one into several.
func Align(value string) (string, []Span) {
	var normalized strings.Builder
	var spans []Span
	source := 0
	gap := false
	for value != "" {
		// Text on both sides of a boundary normalizes independently.
		segment := value[:norm.NFKC.NextBoundaryInString(value, true)]
		value = value[len(segment):]
		span := Span{Start: source, End: source + utf8.RuneCountInString(segment)}
		source = span.End
		for _, r := range norm.NFKC.String(segment) {
			if r = unicode.ToLower(r); isSpace(r) {
				gap = len(spans) > 0
				continue
			}
			if gap {
				normalized.WriteByte(' ')
				spans = append(spans, Span{Start: spans[len(spans)-1].End, End: span.Start})
				gap = false
			}
			normalized.WriteRune(r)
			spans = append(spans, span)
		}
	}
	return normalized.String(), spans
}

// Phonetic is a romanized title. Positions names, for each of its bytes, the
// code point of the title that the byte comes from.
type Phonetic struct {
	Value     string
	Positions []int
}

// Phonetics returns the pinyin and the initials of a normalized title, or two
// empty values when the title has no Chinese characters.
func Phonetics(title string) (full, initials Phonetic) {
	if !strings.ContainsFunc(title, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
		return full, initials
	}
	var fullText, initialsText strings.Builder
	args := pinyin.NewArgs()
	inWord := false
	position := 0
	for _, r := range title {
		if chars := pinyin.SinglePinyin(r, args); len(chars) != 0 && chars[0] != "" {
			syllable := chars[0]
			fullText.WriteString(syllable)
			for range len(syllable) {
				full.Positions = append(full.Positions, position)
			}
			first, size := utf8.DecodeRuneInString(syllable)
			initialsText.WriteRune(first)
			for range size {
				initials.Positions = append(initials.Positions, position)
			}
			inWord = false
		} else if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			fullText.WriteRune(r)
			full.Positions = append(full.Positions, position)
			if !inWord {
				initialsText.WriteRune(r)
				initials.Positions = append(initials.Positions, position)
			}
			inWord = true
		} else {
			inWord = false
		}
		position++
	}
	full.Value, initials.Value = fullText.String(), initialsText.String()
	return full, initials
}

package search

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mozillazg/go-pinyin"
	"golang.org/x/text/unicode/norm"

	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
)

var searchLikeEscaper = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")

func normalizeSearchText(value string) string {
	normalized := strings.ToLower(norm.NFKC.String(value))
	return strings.Join(strings.FieldsFunc(normalized, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
}

func searchPinyinQuery(query string) string {
	if strings.ContainsFunc(query, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == ' ')
	}) {
		return ""
	}
	compressed := strings.ReplaceAll(query, " ", "")
	// Short contains patterns have no usable trigrams even when the input
	// contains enough characters before spaces are removed.
	if len(compressed) < 3 {
		return ""
	}
	return compressed
}

type searchPhoneticText struct {
	value     string
	positions []int
}

func searchTitlePhonetics(title string, positions bool) (searchPhoneticText, searchPhoneticText) {
	var full, initials searchPhoneticText
	if !strings.ContainsFunc(title, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
		return full, initials
	}
	var fullText, initialsText strings.Builder
	args := pinyin.NewArgs()
	inWord := false
	sourceIndex := 0
	for _, r := range title {
		if chars := pinyin.SinglePinyin(r, args); len(chars) != 0 && chars[0] != "" {
			syllable := chars[0]
			fullText.WriteString(syllable)
			first, _ := utf8.DecodeRuneInString(syllable)
			initialsText.WriteRune(first)
			if positions {
				for range syllable {
					full.positions = append(full.positions, sourceIndex)
				}
				initials.positions = append(initials.positions, sourceIndex)
			}
			inWord = false
		} else if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			fullText.WriteRune(r)
			if positions {
				full.positions = append(full.positions, sourceIndex)
			}
			if !inWord {
				initialsText.WriteRune(r)
				if positions {
					initials.positions = append(initials.positions, sourceIndex)
				}
			}
			inWord = true
		} else {
			inWord = false
		}
		sourceIndex++
	}
	full.value, initials.value = fullText.String(), initialsText.String()
	return full, initials
}

func renderSearchSnippet(content, query string, direct bool) searchquery.SearchSnippet {
	const snippetLength = 160
	snippet := searchquery.SearchSnippet{Highlights: []searchquery.SearchHighlight{}}
	runes := []rune(content)
	start, end := 0, 0
	if direct {
		if index := strings.Index(content, query); index >= 0 {
			start = utf8.RuneCountInString(content[:index])
			end = start + utf8.RuneCountInString(query)
		}
	} else if phonetic := searchPinyinQuery(query); phonetic != "" {
		full, initials := searchTitlePhonetics(content, true)
		for _, text := range []searchPhoneticText{full, initials} {
			if index := strings.Index(text.value, phonetic); index >= 0 {
				offset := utf8.RuneCountInString(text.value[:index])
				start, end = text.positions[offset], text.positions[offset+len(phonetic)-1]+1
				break
			}
		}
	}
	window := max(0, start-snippetLength/4)
	snippet.Text = string(runes[window:min(len(runes), window+max(snippetLength, end-window))])
	if start < end {
		snippet.Highlights = append(snippet.Highlights, searchquery.SearchHighlight{Start: start - window, End: end - window})
	}
	return snippet
}

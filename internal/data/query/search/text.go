package search

import (
	"strings"
	"unicode/utf8"

	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	"github.com/AsterLabsHQ/aster-server/internal/data/searchtext"
)

var searchLikeEscaper = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")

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

// renderSearchSnippet cuts the part of a readable text around the first match.
// The match is found in the normalized text, as in the index, and the highlight
// covers the original characters that it comes from.
func renderSearchSnippet(text, query string, direct bool) searchquery.SearchSnippet {
	const snippetLength = 160
	snippet := searchquery.SearchSnippet{Highlights: []searchquery.SearchHighlight{}}
	runes := []rune(text)
	content, spans := searchtext.Align(text)
	start, end := 0, 0
	if direct {
		if index := strings.Index(content, query); index >= 0 && query != "" {
			first := utf8.RuneCountInString(content[:index])
			start, end = spans[first].Start, spans[first+utf8.RuneCountInString(query)-1].End
		}
	} else if phonetic := searchPinyinQuery(query); phonetic != "" {
		full, initials := searchtext.Phonetics(content)
		for _, text := range []searchtext.Phonetic{full, initials} {
			if index := strings.Index(text.Value, phonetic); index >= 0 {
				start = spans[text.Positions[index]].Start
				end = spans[text.Positions[index+len(phonetic)-1]].End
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

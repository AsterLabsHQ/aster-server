package store

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const MaxFieldHelpLinks = 8

type FieldHelpLink struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

func normalizeFieldHelpLinks(links []FieldHelpLink) ([]FieldHelpLink, error) {
	if len(links) == 0 {
		return nil, nil
	}
	invalidLinks := invalid("invalid_field_help_links", "字段填写说明最多包含 8 个不重复的链接，标签最多 100 字，地址须为不含凭据的 HTTP 或 HTTPS 链接且不超过 2048 字节")
	if len(links) > MaxFieldHelpLinks {
		return nil, invalidLinks
	}
	links = slices.Clone(links)
	seen := make(map[FieldHelpLink]bool, len(links))
	for i, link := range links {
		if !utf8.ValidString(link.Label) || !utf8.ValidString(link.URL) ||
			strings.ContainsFunc(link.Label, unicode.IsControl) || strings.ContainsFunc(link.URL, unicode.IsControl) {
			return nil, invalidLinks
		}
		link.Label = strings.TrimSpace(link.Label)
		link.URL = strings.TrimSpace(link.URL)
		if !configText(link.Label, 100) || len(link.URL) > 2048 || !validFieldURL(link.URL) || seen[link] {
			return nil, invalidLinks
		}
		seen[link] = true
		links[i] = link
	}
	return links, nil
}

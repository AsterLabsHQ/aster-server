package store

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSearchDocumentNormalizationAndPinyin(t *testing.T) {
	got, err := searchDocumentContent("# 接口**评审**\n\nＡＰＩ　[链接](https://example.com/hidden)\n\n> `示例`", true)
	if err != nil || got != "接口评审 api 链接 示例" {
		t.Fatalf("normalized Markdown = %q, err = %v", got, err)
	}
	got, err = searchDocumentContent(strings.Repeat("字", maxSearchDocumentRunes+1), false)
	if err != nil || utf8.RuneCountInString(got) != maxSearchDocumentRunes || !utf8.ValidString(got) {
		t.Fatalf("invalid capped content, %d bytes, err = %v", len(got), err)
	}
	full, initials := searchTitlePinyin("接口评审")
	if full != "jiekoupingshen" || initials != "jkps" {
		t.Fatalf("pinyin = %q / %q", full, initials)
	}
	full, initials = searchTitlePinyin("api 接口")
	if full != "apijiekou" || initials != "ajk" {
		t.Fatalf("mixed title pinyin = %q / %q", full, initials)
	}
}

func TestSearchPinyinQueryThreshold(t *testing.T) {
	cases := []struct {
		query string
		want  string
	}{
		{"a", ""},
		{"jk", ""},
		{"j k", ""},
		{"r c", ""},
		{"a  b", ""},
		{"jkp", "jkp"},
		{"j k p", "jkp"},
		{"jkps", "jkps"},
		{"j k p s", "jkps"},
		{"kou ping", "kouping"},
		{"j k!", ""},
		{"接口评审", ""},
	}
	for _, tc := range cases {
		if got := searchPinyinQuery(tc.query); got != tc.want {
			t.Errorf("searchPinyinQuery(%q) = %q, want %q", tc.query, got, tc.want)
		}
	}
}

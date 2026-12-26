package search

import (
	"strings"
	"testing"
	"unicode/utf8"

	searchbiz "github.com/AsterLabsHQ/aster-server/internal/biz/search"
)

func TestSearchDocumentNormalizationAndPinyin(t *testing.T) {
	got, err := searchDocumentContent("", "# 接口**评审**\n\nＡＰＩ　[链接](https://example.com/hidden)\n\n> `示例`", true)
	if err != nil || got != "接口评审 api 链接 示例" {
		t.Fatalf("normalized Markdown = %q, err = %v", got, err)
	}
	got, err = searchDocumentContent("", strings.Repeat("字", maxSearchDocumentRunes+1), false)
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

func TestRecentSearchItemRefValidation(t *testing.T) {
	const validID = "019b76da-a800-7000-8001-000000000001"
	for _, valid := range []searchbiz.RecentSearchItemRef{
		{Kind: "work_item", ProjectID: "proj-1", ID: validID},
		{Kind: "view", ProjectID: "proj-1", ID: "view-1"},
		{Kind: "view", ID: "panorama-1"},
		{Kind: "dashboard", ID: validID},
		{Kind: "dashboard", ProjectID: "proj-1", ID: validID},
	} {
		if err := valid.Validate(); err != nil {
			t.Fatalf("expected valid ref %+v, got %v", valid, err)
		}
	}
	for _, invalid := range []searchbiz.RecentSearchItemRef{
		{Kind: "chart", ID: validID},
		{Kind: "work_item", ID: validID},
		{Kind: "work_item", ProjectID: "proj-1", ID: "not-a-uuid"},
		{Kind: "view", ProjectID: "proj-1", ID: " "},
		{Kind: "view", ProjectID: "bad id", ID: "view-1"},
		{Kind: "dashboard", ID: "not-a-uuid"},
	} {
		if err := invalid.Validate(); err == nil {
			t.Fatalf("expected invalid ref %+v to fail validation", invalid)
		}
	}
}

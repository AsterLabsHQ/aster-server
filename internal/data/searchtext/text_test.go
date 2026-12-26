package searchtext

import (
	"slices"
	"testing"
)

func TestReadableKeepsTheOriginalLetters(t *testing.T) {
	got, err := Readable("# Payment **API**\n\nＡＰＩ　[Link](https://example.com/hidden)\n\n> `Order ID`", true)
	if err != nil || got != "Payment API ＡＰＩ Link Order ID" {
		t.Fatalf("readable Markdown = %q, err = %v", got, err)
	}
	if got, err := Readable(" **Plain**\n text ", false); err != nil || got != "**Plain** text" {
		t.Fatalf("readable text = %q, err = %v", got, err)
	}
}

func TestAlignPointsBackToTheText(t *testing.T) {
	for _, value := range []string{
		"", "  ", "接口评审", "Payment  API", "ＡＰＩ　ﬁx №5", "Cafe\u0301 İstanbul", " \u1112\u1161\u11ab\t글 ", "a\u00a8b", "½ ㎏",
	} {
		normalized, spans := Align(value)
		if want := Normalize(value); normalized != want {
			t.Errorf("Align(%q) = %q, want %q", value, normalized, want)
		}
		if len(spans) != len([]rune(normalized)) {
			t.Errorf("Align(%q) has %d spans for %d code points", value, len(spans), len([]rune(normalized)))
		}
		for _, span := range spans {
			if span.Start < 0 || span.Start > span.End || span.End > len([]rune(value)) {
				t.Errorf("Align(%q) has the span %+v", value, span)
			}
		}
	}
	// One code point became two, and two became one.
	if normalized, spans := Align("ﬁe\u0301"); normalized != "fi\u00e9" ||
		!slices.Equal(spans, []Span{{0, 1}, {0, 1}, {1, 3}}) {
		t.Fatalf("Align = %q %+v", normalized, spans)
	}
}

func TestPhonetics(t *testing.T) {
	full, initials := Phonetics("api 接口")
	if full.Value != "apijiekou" || !slices.Equal(full.Positions, []int{0, 1, 2, 4, 4, 4, 5, 5, 5}) {
		t.Fatalf("pinyin = %+v", full)
	}
	if initials.Value != "ajk" || !slices.Equal(initials.Positions, []int{0, 4, 5}) {
		t.Fatalf("initials = %+v", initials)
	}
	if full, initials := Phonetics("api"); full.Value != "" || initials.Value != "" {
		t.Fatalf("latin title has phonetics %+v %+v", full, initials)
	}
}

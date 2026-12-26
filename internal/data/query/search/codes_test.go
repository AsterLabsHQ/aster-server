package search

import (
	"slices"
	"testing"
)

func TestParseRecordCode(t *testing.T) {
	code := parseRecordCode("story-42")
	if code == nil || code.prefix != "STORY" || code.number != 42 || code.pattern() != "STORY-42%" {
		t.Fatalf("code = %+v", code)
	}
	if !slices.Equal(code.lows[:3], []int64{42, 420, 4200}) || !slices.Equal(code.highs[:3], []int64{42, 429, 4299}) ||
		len(code.lows) != 17 || code.highs[16] != 429999999999999999 {
		t.Fatalf("ranges = %v %v", code.lows, code.highs)
	}
	if code := parseRecordCode("s-999999999999999999"); code == nil || len(code.lows) != 1 {
		t.Fatalf("longest code = %+v", code)
	}
	for _, query := range []string{"", "story", "story-", "story-0", "story-042", "42", "-42", "story-42 login", "story 42", "4story-1", "s-1234567890123456789", "接口-1"} {
		if code := parseRecordCode(query); code != nil {
			t.Errorf("parseRecordCode(%q) = %+v", query, code)
		}
	}
	if none := parseRecordCode("login"); none.pattern() != "" {
		t.Fatalf("pattern without a code = %q", none.pattern())
	}
}

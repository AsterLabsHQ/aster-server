package agent

import (
	"errors"
	"net/url"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestRunPageParams(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		limit int
		code  string
	}{
		{"", 50, ""},
		{"after=10&limit=200", 200, ""},
		{"after=1&after=2", 0, "invalid_query"},
		{"after=", 0, "invalid_query"},
		{"cursor=opaque", 0, "invalid_query"},
		{"after=%XX", 0, "invalid_query"},
		{"limit=0", 0, "invalid_limit"},
		{"limit=201", 0, "invalid_limit"},
		{"limit=1&limit=2", 0, "invalid_query"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			parsed, parseErr := url.ParseQuery(tc.raw)
			_, limit, err := runPageParams(parsed, parseErr, "after")
			if tc.code == "" {
				if err != nil || limit != tc.limit {
					t.Fatalf("got limit %d, error %v", limit, err)
				}
				return
			}
			var public *errs.Error
			if !errors.As(err, &public) || public.Code != tc.code {
				t.Fatalf("got %v, want %s", err, tc.code)
			}
		})
	}
}

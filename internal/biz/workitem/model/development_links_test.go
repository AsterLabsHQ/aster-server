package model

import (
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestDevelopmentLinkInputNormalize(t *testing.T) {
	valid := DevelopmentLinkInput{Kind: "pull_request", URL: "https://code.example.com/aster/web/pull/7", Title: "  Fix the login page ",
		State: "open", DisplayCodes: []string{"REQ-12"}, RecordIDs: []string{"01961409-0ed9-720a-902a-100000000010"}}
	got, err := valid.Normalize()
	if err != nil || got.Title != "Fix the login page" {
		t.Fatalf("got %+v and error %v", got, err)
	}
	for name, change := range map[string]func(*DevelopmentLinkInput){
		"unknown kind":               func(input *DevelopmentLinkInput) { input.Kind = "build" },
		"commit with a state":        func(input *DevelopmentLinkInput) { input.Kind = "commit" },
		"pull request without state": func(input *DevelopmentLinkInput) { input.State = "" },
		"unknown state":              func(input *DevelopmentLinkInput) { input.State = "locked" },
		"script address":             func(input *DevelopmentLinkInput) { input.URL = "javascript:alert(1)" },
		"address without host":       func(input *DevelopmentLinkInput) { input.URL = "https:///pull/7" },
		"address with credentials":   func(input *DevelopmentLinkInput) { input.URL = "https://user:token@code.example.com/pull/7" },
		"address with a quote":       func(input *DevelopmentLinkInput) { input.URL = `https://code.example.com/"x` },
		"long address":               func(input *DevelopmentLinkInput) { input.URL += strings.Repeat("a", 2048) },
		"empty title":                func(input *DevelopmentLinkInput) { input.Title = " " },
		"title of two lines":         func(input *DevelopmentLinkInput) { input.Title = "a\nb" },
		"long title":                 func(input *DevelopmentLinkInput) { input.Title = strings.Repeat("字", 301) },
		"no work item":               func(input *DevelopmentLinkInput) { input.DisplayCodes, input.RecordIDs = nil, nil },
		"repeated code":              func(input *DevelopmentLinkInput) { input.DisplayCodes = []string{"REQ-12", "REQ-12"} },
		"invalid ID":                 func(input *DevelopmentLinkInput) { input.RecordIDs = []string{"REQ-12"} },
		"too many work items": func(input *DevelopmentLinkInput) {
			input.DisplayCodes = strings.Split(strings.Repeat("A-1,", 20)+"A-2", ",")
		},
	} {
		t.Run(name, func(t *testing.T) {
			input := valid
			change(&input)
			if _, err := input.Normalize(); !errs.HasCode(err, "invalid_development_link") {
				t.Fatalf("got error %v", err)
			}
		})
	}
}

func TestParseDisplayCode(t *testing.T) {
	for code, want := range map[string]struct {
		prefix string
		number int64
	}{
		"REQ-1042": {"REQ", 1042}, "req-7": {"REQ", 7},
		"REQ": {}, "REQ-": {}, "-7": {}, "REQ-0": {}, "REQ-007": {}, "REQ-+7": {}, "REQ-7-1": {}, "REQ-99999999999999999999": {},
	} {
		prefix, number, ok := ParseDisplayCode(code)
		if prefix != want.prefix || number != want.number || ok != (want.number != 0) {
			t.Errorf("%s: got %q %d %t", code, prefix, number, ok)
		}
	}
}

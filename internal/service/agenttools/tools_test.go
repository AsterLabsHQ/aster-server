package agenttools

import "testing"

func TestToolPageLimit(t *testing.T) {
	for limit, want := range map[int]int{0: defaultPage, 1: 1, maxPage: maxPage} {
		if got, err := (pageInput{Limit: limit}).limit(); err != nil || got != want {
			t.Errorf("limit %d: got %d, %v", limit, got, err)
		}
	}
	for _, limit := range []int{-1, maxPage + 1} {
		if _, err := (pageInput{Limit: limit}).limit(); err == nil {
			t.Errorf("limit %d was accepted", limit)
		}
	}
}

package model

import "strings"

// A rank places a work item in the saved order of its project. Ranks compare
// byte by byte. An item without a rank uses its identifier instead: identifiers
// start with their creation time, so new items come last without any write.
const (
	rankDigits = "-0123456789abcdefghijklmnopqrstuvwxyz"
	// MaxRankLength bounds the stored text. Longer ranks call for SpacedRank.
	MaxRankLength = 128
)

// RecordPlacement names the work item that a moved item goes next to.
type RecordPlacement struct {
	BeforeID string `json:"beforeId,omitempty"`
	AfterID  string `json:"afterId,omitempty"`
}

// AnchorID returns the named work item.
func (p RecordPlacement) AnchorID() string { return p.BeforeID + p.AfterID }

// RecordRankInput moves work items in the saved order, in the order given.
type RecordRankInput struct {
	RecordIDs []string        `json:"recordIds"`
	Placement RecordPlacement `json:"placement"`
}

// RanksBetween returns count ascending ranks between two ranks. An empty after
// means the start of the order and an empty before means no upper limit.
func RanksBetween(after, before string, count int) []string {
	if count == 0 {
		return nil
	}
	middle := rankBetween(after, before)
	left := (count - 1) / 2
	ranks := append(RanksBetween(after, middle, left), middle)
	return append(ranks, RanksBetween(middle, before, count-1-left)...)
}

// SpacedRank returns the rank for a position when a whole project is ordered
// again. It sorts before every identifier, so later items still come last.
func SpacedRank(position int) string {
	digits := []byte("------i")
	for i := len(digits) - 2; i > 0; i-- {
		digits[i] = rankDigits[position%len(rankDigits)]
		position /= len(rankDigits)
	}
	return string(digits)
}

// rankBetween treats ranks as fractions. It never ends with the lowest digit,
// because nothing would fit before such a rank.
func rankBetween(after, before string) string {
	if before != "" {
		shared := 0
		for shared < len(before) && rankDigit(after, shared) == strings.IndexByte(rankDigits, before[shared]) {
			shared++
		}
		if shared > 0 {
			return before[:shared] + rankBetween(after[min(shared, len(after)):], before[shared:])
		}
	}
	low, high := rankDigit(after, 0), len(rankDigits)
	if before != "" {
		high = strings.IndexByte(rankDigits, before[0])
	}
	if high-low > 1 {
		return rankDigits[(low+high)/2 : (low+high)/2+1]
	}
	if len(before) > 1 {
		return before[:1]
	}
	return rankDigits[low:low+1] + rankBetween(after[min(1, len(after)):], "")
}

func rankDigit(rank string, position int) int {
	if position >= len(rank) {
		return 0
	}
	return strings.IndexByte(rankDigits, rank[position])
}

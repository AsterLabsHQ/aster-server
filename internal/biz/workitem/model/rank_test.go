package model

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func TestRanksBetween(t *testing.T) {
	const first, second = "019b4e8c-1fd2-7a10-8000-000000000001", "019b4e8c-1fd2-7a10-8000-000000000002"
	for _, limits := range [][2]string{{"", ""}, {"", first}, {first, second}, {first, ""}, {"i", "j"}, {"i", "i0"}, {"", "0"}, {"", "-0"}, {"z", ""}} {
		ranks := append([]string{limits[0]}, RanksBetween(limits[0], limits[1], 50)...)
		if limits[1] != "" {
			ranks = append(ranks, limits[1])
		}
		for i := 1; i < len(ranks); i++ {
			if ranks[i-1] >= ranks[i] || strings.HasSuffix(ranks[i], "-") {
				t.Fatalf("ranks between %q and %q are not usable: %q", limits[0], limits[1], ranks[i-1:i+1])
			}
		}
	}

	// Many moves at random places keep the order and stay short.
	order := []string{first, second}
	random := rand.New(rand.NewPCG(1, 2))
	for range 5000 {
		at := random.IntN(len(order))
		after := ""
		if at > 0 {
			after = order[at-1]
		}
		order = slices.Insert(order, at, RanksBetween(after, order[at], 1)[0])
	}
	if !slices.IsSorted(order) || len(slices.Compact(slices.Clone(order))) != len(order) {
		t.Fatal("random moves broke the order")
	}
	if longest := slices.MaxFunc(order, func(a, b string) int { return len(a) - len(b) }); len(longest) > MaxRankLength/2 {
		t.Fatalf("random moves produced a long rank: %q", longest)
	}

	// Moving to the same place again and again grows a rank slowly.
	before, moves := second, 0
	for ; len(before) <= MaxRankLength; moves++ {
		before = RanksBetween(first, before, 1)[0]
	}
	if moves < 300 {
		t.Fatalf("a rank reached its limit after %d moves", moves)
	}
}

func TestSpacedRank(t *testing.T) {
	previous := ""
	for _, position := range []int{0, 1, 36, 37, 1368, 1369, 50000, 5000000} {
		rank := SpacedRank(position)
		if rank <= previous || rank >= "0" || fmt.Sprint(len(rank)) != "7" {
			t.Fatalf("rank %q for position %d does not follow %q", rank, position, previous)
		}
		previous = rank
	}
	if between := RanksBetween(SpacedRank(7), SpacedRank(8), 1)[0]; between <= SpacedRank(7) || between >= SpacedRank(8) {
		t.Fatalf("nothing fits between spaced ranks: %q", between)
	}
}

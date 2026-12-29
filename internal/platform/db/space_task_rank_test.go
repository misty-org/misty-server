package db

import (
	"slices"
	"strings"
	"testing"
)

func TestTasksAtTheEndAndTheTopNeverRunOutOfPlaces(t *testing.T) {
	last, first := taskRankBetween("", ""), taskRankBetween("", "")
	for n := range 100000 {
		next, top := taskRankBetween(last, ""), taskRankBetween("", first)
		if next <= last || top >= first || len(next) > taskRankHead || len(top) > taskRankHead {
			t.Fatalf("task %d: %q after %q, %q above %q", n, next, last, top, first)
		}
		last, first = next, top
	}
}

func TestAPlaceIsAlwaysBetweenItsNeighbours(t *testing.T) {
	for _, pair := range [][2]string{
		{"V", ""}, {"", "V"}, {"V", "W"}, {"V", "V0001"}, {"zz", ""}, {"zzzzzzzz", ""}, {"", "1"}, {"", "0001"}, {"", "00000001"},
		{"A5x", "A5y"}, {"zzzzzzzy", ""}, {strings.Repeat("z", 20), ""}, {"0000V", "000V"},
	} {
		before, after := pair[0], pair[1]
		for range 40 {
			rank := taskRankBetween(before, after)
			if rank == "" || rank <= before || (after != "" && rank >= after) || strings.HasSuffix(rank, "0") {
				t.Fatalf("between %q and %q: %q", before, after, rank)
			}
			if after == "" {
				before = rank
			} else {
				after = rank
			}
		}
	}
	if rank := taskRankBetween(strings.Repeat("z", maxTaskRankLength), ""); rank != "" {
		t.Errorf("after the last place there is: %q", rank)
	}
}

func TestASpreadListKeepsRoomEverywhere(t *testing.T) {
	ranks := taskRanksApart(5000)
	if !slices.IsSorted(ranks) || len(slices.Compact(slices.Clone(ranks))) != len(ranks) {
		t.Fatal("the places aren't in order")
	}
	for n, rank := range ranks[1:] {
		if between := taskRankBetween(ranks[n], rank); between <= ranks[n] || between >= rank || len(between) > taskRankHead {
			t.Fatalf("between %q and %q: %q", ranks[n], rank, between)
		}
	}
	if taskRankBetween(ranks[len(ranks)-1], "") == "" || taskRankBetween("", ranks[0]) == "" {
		t.Error("there is no room at an end")
	}
}

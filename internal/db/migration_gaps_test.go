package db

import (
	"fmt"
	"os"
	"slices"
	"testing"
)

// A till applies only the migrations above the highest number it already has.
// A number that is left out and comes with a later version is therefore never
// applied on an updated till, and the till refuses the file at its next start.

// neverUsedMigrations were skipped long ago and must stay empty: every till is
// past them.
var neverUsedMigrations = []int{125, 126, 127, 128, 129}

// waitingMigrations are still on another branch. No release while one is
// missing. When it is in, this test asks to delete its entry.
var waitingMigrations = map[int]string{
	184: "PR 3189, ut-docs#8894",
}

func migrationGapProblems(have, neverUsed []int, waiting map[int]string, release bool) []string {
	var problems []string
	highest := 0
	if len(have) > 0 {
		highest = slices.Max(have)
	}
	for n := 1; n <= highest; n++ {
		why, waits := waiting[n]
		switch exists, never := slices.Contains(have, n), slices.Contains(neverUsed, n); {
		case exists && never:
			problems = append(problems, fmt.Sprintf("migration %d uses a number every till is already past: take the next free one", n))
		case exists && waits:
			problems = append(problems, fmt.Sprintf("migration %d is here now: delete it from waitingMigrations", n))
		case exists || never:
		case !waits:
			problems = append(problems, fmt.Sprintf("migration %d is missing, but %d is here: a till that applied %d never applies %d", n, highest, highest, n))
		case release:
			problems = append(problems, fmt.Sprintf("no release: migration %d is still missing (%s)", n, why))
		}
	}
	for n := range waiting {
		if n > highest {
			problems = append(problems, fmt.Sprintf("migration %d is above the highest one here (%d): delete it from waitingMigrations", n, highest))
		}
	}
	return problems
}

func TestMigrationNumbersHaveNoGap(t *testing.T) {
	migs, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	have := make([]int, 0, len(migs))
	for _, m := range migs {
		have = append(have, m.Version)
	}
	// GITHUB_WORKFLOW is the name of the running workflow; release.yml, which
	// tests before it publishes, is "Release".
	release := os.Getenv("GITHUB_WORKFLOW") == "Release"
	for _, p := range migrationGapProblems(have, neverUsedMigrations, waitingMigrations, release) {
		t.Error(p)
	}
}

func TestMigrationGapProblems(t *testing.T) {
	waits := map[int]string{3: "PR 1"}
	for name, c := range map[string]struct {
		have, never []int
		waiting     map[int]string
		release     bool
		want        int
	}{
		"no gap":                     {have: []int{1, 2, 3}, release: true},
		"a gap":                      {have: []int{1, 2, 4}, want: 1},
		"never used":                 {have: []int{1, 2, 4}, never: []int{3}, release: true},
		"never used, now taken":      {have: []int{1, 2, 3, 4}, never: []int{3}, want: 1},
		"waiting":                    {have: []int{1, 2, 4}, waiting: waits},
		"waiting, in a release":      {have: []int{1, 2, 4}, waiting: waits, release: true, want: 1},
		"waited for, now here":       {have: []int{1, 2, 3, 4}, waiting: waits, want: 1},
		"waiting above the highest":  {have: []int{1, 2}, waiting: waits, want: 1},
		"waiting hides no other gap": {have: []int{1, 4}, waiting: waits, want: 1},
	} {
		if got := migrationGapProblems(c.have, c.never, c.waiting, c.release); len(got) != c.want {
			t.Errorf("%s: got %q, want %d", name, got, c.want)
		}
	}
}

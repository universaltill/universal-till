package textraster

// run is a stretch of one embedding level, [start, end) in logical order.
type run struct {
	start, end int
	level      int8
}

// visualRuns splits a line's levels into runs and puts them in left-to-right
// visual order (UAX #9 rule L2). Characters inside a run are reordered by the
// shaper, which gets the run's direction.
func visualRuns(levels []int8) []run {
	var runs []run
	for i, l := range levels {
		if i == 0 || l != levels[i-1] {
			runs = append(runs, run{start: i, end: i + 1, level: l})
			continue
		}
		runs[len(runs)-1].end = i + 1
	}
	highest, lowestOdd := int8(0), int8(127)
	for _, r := range runs {
		highest = max(highest, r.level)
		if r.level%2 == 1 {
			lowestOdd = min(lowestOdd, r.level)
		}
	}
	for l := highest; l >= lowestOdd && l > 0; l-- {
		for i := 0; i < len(runs); {
			if runs[i].level < l {
				i++
				continue
			}
			j := i
			for j < len(runs) && runs[j].level >= l {
				j++
			}
			for a, b := i, j-1; a < b; a, b = a+1, b-1 {
				runs[a], runs[b] = runs[b], runs[a]
			}
			i = j
		}
	}
	return runs
}

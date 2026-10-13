package layer

import (
	"fmt"
	"math"
	"sort"
)

// largestRemainder splits total (a whole number) in proportion to weights, into whole
// numbers that sum to exactly total. Ties go to the earlier key in sorted order, so the
// result is deterministic.
func largestRemainder(total float64, weights map[string]float64) (map[string]float64, error) {
	if total != math.Round(total) || total < 0 {
		return nil, fmt.Errorf("allocate %g: want a whole, non-negative number", total)
	}
	var sum float64
	keys := make([]string, 0, len(weights))
	for k, w := range weights {
		if w < 0 || math.IsNaN(w) {
			return nil, fmt.Errorf("allocate: weight %g for %s", w, k)
		}
		sum += w
		keys = append(keys, k)
	}
	if total == 0 {
		return map[string]float64{}, nil
	}
	if sum == 0 {
		return nil, fmt.Errorf("allocate %g: all weights are zero", total)
	}
	sort.Strings(keys)
	out := make(map[string]float64, len(keys))
	type rem struct {
		k string
		r float64
	}
	rems := make([]rem, 0, len(keys))
	var given float64
	for _, k := range keys {
		exact := total * weights[k] / sum
		f := math.Floor(exact)
		out[k] = f
		given += f
		rems = append(rems, rem{k, exact - f})
	}
	sort.SliceStable(rems, func(i, j int) bool { return rems[i].r > rems[j].r })
	for i := 0; given < total; i++ {
		out[rems[i].k]++
		given++
	}
	for k, v := range out {
		if v == 0 {
			delete(out, k)
		}
	}
	return out, nil
}
